// Package skill keeps the skills of a person: guides for AI, such as how to write code or a
// commit message, with the scripts and other files that they use. Every agent that gets one
// does what it says, and an AI can be led astray by what it reads on the web or in a
// repository. So the chat that leads and its agents may write a skill, but it only counts
// after the person agreed (Propose).
//
// A skill takes room in the context of a model, so nobody gets all of them. An agent that an
// AI leads gets those that the AI chose for its task, and those that the person wants in
// every task (core/ai/skills.go). The leading chat sees only the ones that the person marked
// for it. Both see a name and a sentence, and read the rest when they need it. A skill that
// the person turned off is not there for either.
package skill

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"log/slog"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/alphanusa/public_jentera_be/core"
	"github.com/alphanusa/public_jentera_be/core/action"
	"github.com/alphanusa/public_jentera_be/core/ai"
	"github.com/alphanusa/public_jentera_be/core/audit"
	"github.com/alphanusa/public_jentera_be/core/permission"
)

// When an agent that an AI leads gets a skill.
const (
	Chosen = "chosen" // for its task, by the AI
	Always = "always"
	Never  = "never"
)

const (
	// maxAbout is how long the sentence about a skill may be, and maxNeeds what it needs,
	// both in characters. They are those of agentskills.io.
	maxAbout = 1024
	// ShortAbout is how much of that sentence an AI gets before it reads the skill.
	ShortAbout = 300
	maxNeeds   = 500
	// maxSkills is how many a person may have: an AI that chooses reads the names of all.
	maxSkills = 50
)

// Record is a skill. The gorm tags are only for storage that uses GORM.
type Record struct {
	ID        uuid.UUID
	OwnerID   uuid.UUID
	Name      string
	About     string // what it is for, in a sentence
	Needs     string // such as a program or a system, or ""
	Worker    string
	Leader    bool
	Enabled   bool
	Active    bool      // a person agreed to it
	Scripts   bool      // Content has something to run
	Content   Content   `gorm:"serializer:json"`
	Proposal  *Proposal `gorm:"serializer:json"`
	Proposed  *Content  `gorm:"serializer:json"` // the content of Proposal
	CreatedAt time.Time
	UpdatedAt time.Time
}

// Proposal is what a leading chat, or one of its agents, wants a skill to be.
type Proposal struct {
	About   string    `json:"about"`
	Needs   string    `json:"needs"`
	Worker  string    `json:"worker"`
	Scripts bool      `json:"scripts"`
	Reason  string    `json:"reason"`
	Chat    core.Ref  `json:"chat"`
	App     core.Ref  `json:"app"`   // the connection
	Agent   *Agent    `json:"agent"` // nil when the chat itself proposed it
	At      time.Time `json:"created_at"`
}

// Agent is who proposes a skill when that is not the leading chat itself.
type Agent struct {
	Provider string    `json:"provider"`
	Session  core.Ref  `json:"session"`
	Task     *core.Ref `json:"task"`
}

// goesOn reports whether a proposal is of the same work as an earlier one.
func (a *Agent) goesOn(from *Agent) bool {
	return from != nil && (a.Session.ID == from.Session.ID || a.Task != nil && from.Task != nil && a.Task.ID == from.Task.ID)
}

// Repository is the storage this package needs. What is not there is core.ErrNotFound, and
// a second one with the name of another of the same owner core.ErrDuplicate.
type Repository interface {
	Create(ctx context.Context, r *Record) error
	Find(ctx context.Context, id uuid.UUID) (*Record, error)
	// List returns those of an owner by name, without Content and Proposed, which can be large.
	List(ctx context.Context, owner uuid.UUID) ([]Record, error)
	Update(ctx context.Context, r *Record) error
	Delete(ctx context.Context, id uuid.UUID) error
}

// Skill is a skill as the API lists it.
type Skill struct {
	ID        uuid.UUID `json:"id"`
	Name      string    `json:"name"`
	About     string    `json:"about"`
	Needs     string    `json:"needs"`
	Worker    string    `json:"worker"`
	Leader    bool      `json:"leader"`
	Enabled   bool      `json:"enabled"`
	Active    bool      `json:"active"`
	Scripts   bool      `json:"scripts"`
	Proposal  *Proposal `json:"proposal"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// Detail is a skill with its files.
type Detail struct {
	Skill
	Content  Content  `json:"content"`
	Proposed *Content `json:"proposed"`
}

func view(r *Record) Skill {
	return Skill{ID: r.ID, Name: r.Name, About: r.About, Needs: r.Needs, Worker: r.Worker, Leader: r.Leader, Enabled: r.Enabled, Active: r.Active, Scripts: r.Scripts,
		Proposal: r.Proposal, CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt}
}

func detail(r *Record) *Detail { return &Detail{view(r), r.Content, r.Proposed} }

// Input is what a person fills in.
type Input struct {
	Name    string
	About   string
	Needs   string
	Worker  string
	Leader  bool
	Content Content
}

// Service keeps the skills.
type Service struct {
	repo   Repository
	audit  *audit.Service
	events *core.Events
	// notify tells a person about a proposal.
	notify func(ctx context.Context, owner uuid.UUID, r *Record)
	// changing is held from reading a skill until it is stored again, because an editor
	// saves several files of one skill at once.
	changing sync.Mutex
}

func New(repo Repository, log *audit.Service, events *core.Events, notify func(ctx context.Context, owner uuid.UUID, r *Record)) *Service {
	return &Service{repo: repo, audit: log, events: events, notify: notify}
}

// The name is also that of a folder on the servers.
var namePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,63}$`)

var errTaken = core.Conflict("name_taken", "Sudah ada skill dengan nama itu")

func bad(message string) error {
	return core.NewError(http.StatusBadRequest, "validation_error", message)
}

// fill checks the input and puts it into r.
func (in Input) fill(r *Record) error {
	line := func(text string) string { return strings.Join(strings.Fields(text), " ") }
	about, needs := line(in.About), line(in.Needs)
	switch {
	case !namePattern.MatchString(in.Name):
		return bad("Nama skill hanya berisi huruf kecil, angka, dan tanda hubung, paling panjang 64 karakter")
	case about == "" || utf8.RuneCountInString(about) > maxAbout || !utf8.ValidString(about) || strings.ContainsRune(about, 0):
		return bad("Kegunaan skill wajib diisi, paling panjang 1024 karakter")
	case utf8.RuneCountInString(needs) > maxNeeds || !utf8.ValidString(needs) || strings.ContainsRune(needs, 0):
		return bad("Kebutuhan skill paling panjang 500 karakter")
	case !slices.Contains([]string{Chosen, Always, Never}, in.Worker):
		return bad("worker harus chosen, always, atau never")
	}
	content, err := in.Content.clean()
	if err != nil {
		return err
	}
	r.Name, r.About, r.Needs, r.Worker, r.Leader, r.Content, r.Scripts, r.Active, r.UpdatedAt = in.Name, about, needs, in.Worker, in.Leader, content, content.scripts(), true, time.Now()
	return nil
}

// List returns the skills of a person.
func (s *Service) List(ctx context.Context, owner uuid.UUID) ([]Skill, error) {
	rows, err := s.repo.List(ctx, owner)
	list := make([]Skill, len(rows))
	for i := range rows {
		list[i] = view(&rows[i])
	}
	return list, err
}

// Get returns a skill with its files.
func (s *Service) Get(ctx context.Context, owner, id uuid.UUID) (*Detail, error) {
	r, err := s.find(ctx, owner, id)
	if err != nil {
		return nil, err
	}
	return detail(r), nil
}

// Create adds a skill for the person in ctx.
func (s *Service) Create(ctx context.Context, in Input) (*Detail, error) {
	r := &Record{ID: core.NewID(), OwnerID: core.Actor(ctx).ID, Enabled: true}
	if err := in.fill(r); err != nil {
		return nil, err
	}
	r.CreatedAt = r.UpdatedAt
	rows, err := s.repo.List(ctx, r.OwnerID)
	if err != nil {
		return nil, err
	}
	if err := s.create(ctx, r, len(rows)); err != nil {
		return nil, err
	}
	s.record(ctx, "skill.create", r)
	return detail(r), nil
}

// create adds a skill to the others, of which there are this many.
func (s *Service) create(ctx context.Context, r *Record, others int) error {
	if others >= maxSkills {
		return core.Conflict("too_many_skills", "Skill sudah mencapai batas 50. Hapus yang tidak dipakai")
	}
	err := s.repo.Create(ctx, r)
	if errors.Is(err, core.ErrDuplicate) {
		err = errTaken
	}
	return err
}

// Change is what an AI wants to change in a skill. What is empty stays as it is.
type Change struct {
	Name   string
	About  string
	Needs  string
	Worker string
	Text   string
	Files  []File   // new ones, and those that get another text
	Remove []string // paths of files
	Reason string
	Agent  *Agent // who proposes it, if that is not the leading chat itself
}

// Propose stores what the AI in ctx wants a skill of its owner to be: a new one, or a change
// of the one with that name. What was proposed before for that skill goes on from there, but
// an agent does not touch what somebody else proposed, because it never saw that. Who reads the skill besides the agents stays the choice of the person.
func (s *Service) Propose(ctx context.Context, owner uuid.UUID, change Change) (*Skill, error) {
	s.changing.Lock()
	defer s.changing.Unlock()
	rows, err := s.repo.List(ctx, owner)
	if err != nil {
		return nil, err
	}
	now := time.Now()
	r := &Record{ID: core.NewID(), OwnerID: owner, Name: change.Name, Worker: Chosen, Enabled: true, Content: Content{Files: []File{}}, CreatedAt: now, UpdatedAt: now}
	at := slices.IndexFunc(rows, func(r Record) bool { return r.Name == change.Name })
	if at >= 0 {
		if !rows[at].Enabled {
			return nil, core.Conflict("skill_off", "The user turned this skill off. Ask them before you change it")
		}
		if change.Agent != nil && rows[at].Proposal != nil && !change.Agent.goesOn(rows[at].Proposal.Agent) {
			return nil, core.Conflict("proposal_waits", "Sudah ada usulan lain untuk skill itu yang menunggu user")
		}
		if r, err = s.repo.Find(ctx, rows[at].ID); err != nil {
			return nil, err
		}
	}
	in := Input{Name: r.Name, About: r.About, Needs: r.Needs, Worker: r.Worker, Content: r.Content}
	if r.Proposal != nil {
		in.About, in.Needs, in.Worker, in.Content = r.Proposal.About, r.Proposal.Needs, r.Proposal.Worker, *r.Proposed
	}
	for _, field := range []struct {
		to   *string
		from string
	}{{&in.About, change.About}, {&in.Needs, change.Needs}, {&in.Worker, change.Worker}, {&in.Content.Text, change.Text}} {
		if field.from != "" {
			*field.to = field.from
		}
	}
	replaced := func(f File) bool {
		return slices.Contains(change.Remove, f.Path) || slices.ContainsFunc(change.Files, func(n File) bool { return n.Path == f.Path })
	}
	in.Content.Files = append(slices.DeleteFunc(slices.Clone(in.Content.Files), replaced), change.Files...)
	var wanted Record
	if err := in.fill(&wanted); err != nil {
		return nil, err
	}
	via := core.ViaFrom(ctx)
	r.Proposal, r.Proposed = &Proposal{About: wanted.About, Needs: wanted.Needs, Worker: wanted.Worker, Scripts: wanted.Scripts, Reason: change.Reason, App: via.Connection, Agent: change.Agent, At: now}, &wanted.Content
	if via.Chat != nil {
		r.Proposal.Chat = *via.Chat
	}
	if at >= 0 {
		err = s.repo.Update(ctx, r)
	} else {
		err = s.create(ctx, r, len(rows))
	}
	if err != nil {
		return nil, err
	}
	s.record(ctx, "skill.propose", r)
	s.notify(ctx, owner, r)
	v := view(r)
	return &v, nil
}

// maxWritten is how many skills an agent may propose in one turn: a person has to read each.
const maxWritten = 3

// FromAgent proposes the skills that an agent wrote as folders, and returns what its leader
// should know of that. got are the names of the skills that it was given.
func (s *Service) FromAgent(ctx context.Context, owner uuid.UUID, run *ai.RunRecord, got []string, wrote []ai.Skill) string {
	by := &Agent{Provider: run.Provider, Session: core.Ref{ID: *run.SessionID, Name: run.SessionName}, Task: core.RefOf(run.TaskID, run.TaskTitle)}
	rows, err := s.repo.List(ctx, owner)
	if err != nil {
		slog.Error("Listing the skills failed", "error", err)
		return "Skill dari worker ini tidak tersimpan karena kesalahan di Jentera."
	}
	notes := []string{}
	for i, folder := range wrote {
		change := Change{Name: folder.Name, Agent: by}
		for _, f := range folder.Files {
			if f.Path == guideFile {
				var fields map[string]string
				fields, change.Text = frontMatter(string(f.Data))
				change.About, change.Needs, change.Reason = fields["description"], fields["compatibility"], action.Cut(fields["reason"], 300)
			} else {
				change.Files = append(change.Files, File{Path: f.Path, Data: f.Data})
			}
		}
		unread := slices.ContainsFunc(rows, func(r Record) bool { return r.Name == folder.Name && r.Active && r.Enabled }) && !slices.Contains(got, folder.Name)
		switch {
		case i >= maxWritten:
			err = core.Conflict("too_many", "Satu giliran paling banyak mengusulkan 3 skill")
		case unread:
			err = core.Conflict("skill_unread", "Skill itu sudah ada, dan worker ini tidak menerimanya. Pilih skill itu untuk worker yang akan mengubahnya, atau ubah sendiri dengan save_skill")
		default:
			_, err = s.Propose(ctx, owner, change)
		}
		note := "Skill " + action.Cut(folder.Name, 64)
		var known *core.APIError
		switch {
		case err == nil:
			note += " dari worker ini menunggu persetujuan user di halaman Skill."
		case errors.As(err, &known):
			note += " dari worker ini tidak diusulkan: " + known.Message + "."
		default:
			slog.Error("Storing the skill of an agent failed", "run_id", run.ID, "error", err)
			note += " dari worker ini tidak tersimpan karena kesalahan di Jentera."
		}
		notes = append(notes, note)
	}
	return strings.Join(notes, " ")
}

// Reject drops a proposal. A skill that was only that is gone then.
func (s *Service) Reject(ctx context.Context, owner, id uuid.UUID) error {
	s.changing.Lock()
	defer s.changing.Unlock()
	r, err := s.find(ctx, owner, id)
	if err != nil {
		return err
	}
	if r.Proposal == nil {
		return core.Conflict("no_proposal", "Usulan itu sudah tidak ada")
	}
	r.Proposal, r.Proposed = nil, nil
	if r.Active {
		err = s.repo.Update(ctx, r)
	} else {
		err = s.repo.Delete(ctx, id)
	}
	if err == nil {
		s.record(ctx, "skill.reject", r)
	}
	return err
}

// Update changes a skill. That is also how a person agrees to a proposal, with or without
// changes of their own, so what counts is always what they saw. Agents that run already keep
// the old skill.
func (s *Service) Update(ctx context.Context, owner, id uuid.UUID, in Input) (*Detail, error) {
	s.changing.Lock()
	defer s.changing.Unlock()
	r, err := s.find(ctx, owner, id)
	if err != nil {
		return nil, err
	}
	if err := in.fill(r); err != nil {
		return nil, err
	}
	r.Proposal, r.Proposed = nil, nil
	if err := s.repo.Update(ctx, r); errors.Is(err, core.ErrDuplicate) {
		return nil, errTaken
	} else if err != nil {
		return nil, err
	}
	s.record(ctx, "skill.update", r)
	return detail(r), nil
}

// Enable turns a skill on or off. One that is off stays as it is, but no AI sees it.
func (s *Service) Enable(ctx context.Context, owner, id uuid.UUID, on bool) (*Detail, error) {
	s.changing.Lock()
	defer s.changing.Unlock()
	r, err := s.find(ctx, owner, id)
	if err != nil {
		return nil, err
	}
	if r.Enabled == on {
		return detail(r), nil
	}
	r.Enabled, r.UpdatedAt = on, time.Now()
	if err := s.repo.Update(ctx, r); err != nil {
		return nil, err
	}
	action := "skill.disable"
	if on {
		action = "skill.enable"
	}
	s.record(ctx, action, r)
	return detail(r), nil
}

// guideFile is the path of the guide itself, next to those of Content.Files.
const guideFile = "SKILL.md"

// file returns a file of a skill that a person agreed to, and its version.
func (r *Record) file(path string) (data []byte, version string, err error) {
	if !r.Active {
		return nil, "", core.ErrNotFound
	}
	data = []byte(r.Content.Text)
	if path != guideFile {
		at := slices.IndexFunc(r.Content.Files, func(f File) bool { return f.Path == path })
		if at < 0 {
			return nil, "", core.ErrNotFound
		}
		data = r.Content.Files[at].bytes()
	}
	sum := sha256.Sum256(data)
	return data, hex.EncodeToString(sum[:16]), nil
}

// File returns one file of a skill, and its version for SaveFile.
func (s *Service) File(ctx context.Context, owner, id uuid.UUID, path string) (data []byte, version string, err error) {
	r, err := s.find(ctx, owner, id)
	if err != nil {
		return nil, "", err
	}
	return r.file(path)
}

// SaveFile replaces one file of a skill, for an editor on the computer of the person. match
// is the version that it replaces, or "*" for any. A proposal stays.
func (s *Service) SaveFile(ctx context.Context, owner, id uuid.UUID, path string, data []byte, match string) (version string, err error) {
	s.changing.Lock()
	defer s.changing.Unlock()
	r, err := s.find(ctx, owner, id)
	if err != nil {
		return "", err
	}
	_, now, err := r.file(path)
	if err != nil {
		return "", err
	}
	if match != "*" && match != now {
		return "", core.Conflict("file_changed", "File ini sudah berubah sejak dibuka")
	}
	in := Input{Name: r.Name, About: r.About, Needs: r.Needs, Worker: r.Worker, Leader: r.Leader, Content: r.Content}
	if path == guideFile {
		in.Content.Text = string(data)
	} else {
		in.Content.Files = slices.Clone(in.Content.Files)
		at := slices.IndexFunc(in.Content.Files, func(f File) bool { return f.Path == path })
		in.Content.Files[at] = File{Path: path, Data: data}
	}
	if err := in.fill(r); err != nil {
		return "", err
	}
	if err := s.repo.Update(ctx, r); err != nil {
		return "", err
	}
	s.record(ctx, "skill.update", r)
	_, version, err = r.file(path)
	return version, err
}

// Delete removes a skill. A task that waits starts without it.
func (s *Service) Delete(ctx context.Context, owner, id uuid.UUID) error {
	r, err := s.find(ctx, owner, id)
	if err != nil {
		return err
	}
	if err := s.repo.Delete(ctx, id); err != nil {
		return err
	}
	s.record(ctx, "skill.delete", r)
	return nil
}

func (s *Service) find(ctx context.Context, owner, id uuid.UUID) (*Record, error) {
	r, err := s.repo.Find(ctx, id)
	if err == nil && r.OwnerID != owner {
		err = core.ErrNotFound
	}
	return r, err
}

func (s *Service) record(ctx context.Context, action string, r *Record) {
	s.audit.Record(ctx, audit.Entry{Action: action, Details: map[string]any{"skill": r.Name}})
	s.events.Publish(core.Event{Type: "skill.updated", Permission: permission.MCPManage, Data: map[string]any{"id": r.ID}})
}

// Usable reports whether AI may use the skill.
func (s *Skill) Usable() bool { return s.Active && s.Enabled }

// Check reports whether an AI may choose these skills of a person for an agent.
func (s *Service) Check(ctx context.Context, owner uuid.UUID, names []string) error {
	if len(names) == 0 {
		return nil
	}
	list, err := s.List(ctx, owner)
	if err != nil {
		return err
	}
	usable := []string{}
	for _, one := range list {
		if one.Usable() && one.Worker != Never {
			usable = append(usable, one.Name)
		}
	}
	for _, name := range names {
		if !slices.Contains(usable, name) {
			unknown := core.NewError(http.StatusBadRequest, "unknown_skill", "The user has no skill for agents with the name "+name+". These are the names")
			unknown.Data = usable
			return unknown
		}
	}
	return nil
}

// ForAgent returns what an agent gets of the skills of a person: those that its leader
// chose, if they are still there, and those for every agent. Of the others that are on it
// gets the name alone, so that it does not propose one that exists.
func (s *Service) ForAgent(ctx context.Context, owner uuid.UUID, chosen []string) ([]ai.Skill, error) {
	list, err := s.List(ctx, owner)
	if err != nil {
		return nil, err
	}
	skills := []ai.Skill{}
	for _, one := range list {
		if !one.Usable() || one.Worker == Never || one.Worker == Chosen && !slices.Contains(chosen, one.Name) {
			if one.Enabled {
				skills = append(skills, ai.Skill{Name: one.Name})
			}
			continue
		}
		r, err := s.repo.Find(ctx, one.ID)
		if errors.Is(err, core.ErrNotFound) {
			continue // just deleted
		}
		if err != nil {
			return nil, err
		}
		got := ai.Skill{Name: r.Name, About: action.Cut(r.About, ShortAbout), Needs: r.Needs, Always: r.Worker == Always, Files: []ai.SkillFile{{Path: guideFile, Data: []byte(r.Content.Text)}}}
		for _, f := range r.Content.Files {
			got.Files = append(got.Files, ai.SkillFile{Path: f.Path, Data: f.bytes(), Run: f.Script()})
		}
		skills = append(skills, got)
	}
	return skills, nil
}
