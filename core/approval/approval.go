// Package approval lets a person decide about every command that wants to run as root.
// jentera-sudo on the server sends the command; the answer is a signature over exactly
// the bytes it sent.
package approval

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/alphanusa/public_jentera_be/core"
	"github.com/alphanusa/public_jentera_be/core/audit"
	"github.com/alphanusa/public_jentera_be/core/emergency"
	"github.com/alphanusa/public_jentera_be/core/permission"
)

// Levels of the setting that asks people to verify themselves again.
const (
	ConfirmOff   = "off"
	ConfirmBasic = "basic"
	ConfirmMFA   = "mfa"
)

// Servers signs permits; server.Service satisfies it.
type Servers interface {
	// ID returns the id of this Jentera.
	ID() uuid.UUID
	// Permit returns the signing key and why permits are held back ("": they are not).
	Permit(ctx context.Context, id uuid.UUID) (ed25519.PrivateKey, string, error)
}

// Origin is where a request says it came from.
type Origin struct {
	Session *core.Ref // nil when it names none that is known
	Check   string    // whether the SSH login agrees: "match", "mismatch", or "unknown"
	Via     core.Via  // the AI that works there
}

// Sessions tells where a request came from.
type Sessions interface {
	Origin(ctx context.Context, serverID uuid.UUID, sessionID, loginID string) Origin
}

// Emergency says whether permits are stopped; emergency.Service satisfies it.
type Emergency interface{ Check() error }

// Service holds the requests until someone answers them.
type Service struct {
	repo      Repository
	servers   Servers
	sessions  Sessions
	emergency Emergency
	audit     *audit.Service
	events    *core.Events
	onPending func(ctx context.Context, request *Approval)

	mu      sync.Mutex
	waiting map[uuid.UUID]*waiting
}

func New(repo Repository, servers Servers, sessions Sessions, emergency Emergency, audit *audit.Service, events *core.Events) *Service {
	return &Service{repo: repo, servers: servers, sessions: sessions, emergency: emergency, audit: audit, events: events, waiting: map[uuid.UUID]*waiting{}}
}

// OnPending sets what is told about every new request that a person has to answer. It must
// not block. Requests during an emergency stop are left out: nobody can approve them.
func (s *Service) OnPending(f func(ctx context.Context, request *Approval)) { s.onPending = f }

// Approval is a request as the API shows it.
type Approval struct {
	ID                  uuid.UUID  `json:"id"`
	Server              core.Ref   `json:"server"`
	Session             *core.Ref  `json:"session"`
	SessionCheck        string     `json:"session_check"`
	Connection          *core.Ref  `json:"connection"`
	Chat                *core.Ref  `json:"chat"`
	Username            string     `json:"username"`
	Argv                []string   `json:"argv"`
	Exe                 string     `json:"exe"`
	Command             string     `json:"command"`
	HasHiddenCharacters bool       `json:"has_hidden_characters"`
	Reason              string     `json:"reason"`
	WritableArgs        []string   `json:"writable_args"`
	Terminal            bool       `json:"terminal"`
	CanAlwaysAllow      bool       `json:"can_always_allow"`
	Status              string     `json:"status"`
	RuleID              *uuid.UUID `json:"rule_id"`
	DecidedBy           *core.Ref  `json:"decided_by"`
	DecidedAt           *time.Time `json:"decided_at"`
	DeliveredAt         *time.Time `json:"delivered_at"`
	CreatedAt           time.Time  `json:"created_at"`
	ExpiresAt           time.Time  `json:"expires_at"`
}

// View returns a stored request as the API shows it.
func View(r *Record) *Approval {
	text, hidden := command(r.Argv)
	exe, hiddenExe := visible(r.Exe)
	reason, _ := visible(r.Reason)
	return &Approval{ID: r.ID, Server: core.Ref{ID: r.ServerID, Name: r.ServerName}, Session: core.RefOf(r.SessionID, r.SessionName), SessionCheck: r.SessionCheck,
		Connection: core.RefOf(r.ConnectionID, r.ConnectionName), Chat: core.RefOf(r.ChatID, r.ChatName),
		Username: r.Username, Argv: r.Argv, Exe: exe, Command: text, HasHiddenCharacters: hidden || hiddenExe, Reason: reason,
		WritableArgs: r.WritableArgs, Terminal: r.Terminal, CanAlwaysAllow: onlyOnce(r) == "", Status: r.Status, RuleID: r.RuleID,
		DecidedBy: core.RefOf(r.DecidedByID, r.DecidedByName), DecidedAt: r.DecidedAt, DeliveredAt: r.DeliveredAt, CreatedAt: r.CreatedAt, ExpiresAt: r.ExpiresAt}
}

// onlyOnce says why "always" cannot cover the request ("": it can).
func onlyOnce(r *Record) string {
	switch {
	case len(r.WritableArgs) > 0:
		return "Command ini memakai file yang masih bisa diubah, jadi tidak bisa diizinkan seterusnya"
	case r.Terminal:
		return "Command ini menerima ketikan di terminal, jadi tidak bisa diizinkan seterusnya"
	}
	return ""
}

func (s *Service) Get(ctx context.Context, id uuid.UUID) (*Approval, error) {
	row, err := s.repo.Find(ctx, id)
	if err != nil {
		return nil, err
	}
	return View(row), nil
}

// OfConnection returns the last requests of an AI connection, newest first.
func (s *Service) OfConnection(ctx context.Context, connectionID uuid.UUID) ([]*Approval, error) {
	rows, err := s.repo.OfConnection(ctx, connectionID, 50)
	list := make([]*Approval, len(rows))
	for i := range rows {
		list[i] = View(&rows[i])
	}
	return list, err
}

// changed reads the request again and sends it to the browsers.
func (s *Service) changed(ctx context.Context, id uuid.UUID) (*Record, error) {
	row, err := s.repo.Find(ctx, id)
	if err != nil {
		return nil, err
	}
	s.events.Publish(core.Event{Type: "approval.updated", Data: View(row), Permission: permission.SessionRead})
	return row, nil
}

func (s *Service) record(ctx context.Context, action, outcome string, r *Record, details map[string]any) {
	if details == nil {
		details = map[string]any{}
	}
	details["approval_id"] = r.ID
	details["command"], _ = command(r.Argv)
	if r.Terminal {
		details["terminal"] = true
	}
	entry := audit.Entry{Action: action, Outcome: outcome, Server: core.Ref{ID: r.ServerID, Name: r.ServerName}, Details: details, Activity: r.ActivityID, Step: r.StepID}
	if session := core.RefOf(r.SessionID, r.SessionName); session != nil {
		entry.Session = *session
	}
	s.audit.Record(ctx, entry)
}

// Confirmation says how the person verified themselves again.
type Confirmation struct {
	ACR      string    `json:"acr"`
	AMR      []string  `json:"amr"`
	AuthTime time.Time `json:"auth_time"`
}

// CheckApprove returns why the request cannot be approved now, and how strongly the
// person must verify themselves first (ConfirmOff: not at all).
func (s *Service) CheckApprove(ctx context.Context, id uuid.UUID, always bool) (level string, err error) {
	row, err := s.repo.Find(ctx, id)
	if err != nil {
		return "", err
	}
	if err := s.approvable(ctx, row, always); err != nil {
		return "", err
	}
	return s.repo.SudoConfirmation(ctx)
}

func (s *Service) approvable(ctx context.Context, row *Record, always bool) error {
	if row.Status != StatusPending || !time.Now().Before(row.ExpiresAt) {
		return s.alreadyDecided(ctx, row.ID)
	}
	if err := s.emergency.Check(); err != nil {
		return err
	}
	_, held, err := s.servers.Permit(ctx, row.ServerID)
	if err != nil {
		return err
	}
	if held != "" {
		return core.Conflict("sudo_held", "Izin sudo di server ini sedang ditahan: "+held)
	}
	if why := onlyOnce(row); always && why != "" {
		return core.Conflict("always_not_allowed", why)
	}
	return nil
}

func (s *Service) alreadyDecided(ctx context.Context, id uuid.UUID) error {
	s.expire(ctx) // so that the answer below says "expired" and not "pending"
	row, err := s.repo.Find(ctx, id)
	if err != nil {
		return err
	}
	e := core.Conflict("already_decided", "Permintaan ini sudah dijawab atau sudah berakhir")
	e.Data = View(row)
	return e
}

// Approve gives the permit in the name of the person in ctx. The caller has checked
// their permission. confirmed is the level at which they verified themselves, with
// proof, or ConfirmOff.
func (s *Service) Approve(ctx context.Context, id uuid.UUID, always bool, confirmed string, proof *Confirmation) (*Approval, error) {
	level, err := s.CheckApprove(ctx, id, always)
	if err != nil {
		return nil, err
	}
	if Stronger(level, confirmed) != confirmed {
		// Someone turned the setting up in the meantime.
		return nil, core.Conflict("confirmation_failed", "Verifikasi kurang kuat")
	}
	return s.decide(ctx, id, StatusApproved, always, proof)
}

// Deny refuses the request in the name of the person in ctx.
func (s *Service) Deny(ctx context.Context, id uuid.UUID) (*Approval, error) {
	return s.decide(ctx, id, StatusDenied, false, nil)
}

func (s *Service) decide(ctx context.Context, id uuid.UUID, status string, always bool, proof *Confirmation) (*Approval, error) {
	row, err := s.repo.Find(ctx, id)
	if err != nil {
		return nil, err
	}
	actor, now := core.Actor(ctx), time.Now()
	row.Status, row.DecidedByID, row.DecidedByName, row.DecidedAt = status, &actor.ID, &actor.Name, &now
	details := map[string]any{}
	if proof != nil {
		if row.Confirmation, err = json.Marshal(proof); err != nil {
			return nil, err
		}
		details["confirmation"] = proof
	}
	var rule *Rule
	if always {
		rule = &Rule{ID: core.NewID(), ServerID: row.ServerID, Exe: row.Exe, Argv: row.Argv, CreatedByID: actor.ID, CreatedByName: actor.Name, CreatedAt: now}
	}
	ok, err := s.repo.Decide(ctx, row, rule)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, s.alreadyDecided(ctx, id)
	}
	// Decided: what follows must not depend on the request any more.
	ctx = context.WithoutCancel(ctx)
	s.answer(id)
	if status == StatusApproved {
		s.record(ctx, "sudo.approve", audit.Success, row, details)
	} else {
		s.record(ctx, "sudo.deny", audit.Denied, row, details)
	}
	if rule != nil {
		s.record(ctx, "sudo.rule_create", audit.Success, row, map[string]any{"rule_id": rule.ID})
	}
	if row, err = s.changed(ctx, id); err != nil {
		return nil, err
	}
	return View(row), nil
}

// RuleView is a rule as the API shows it.
type RuleView struct {
	ID        uuid.UUID `json:"id"`
	Server    core.Ref  `json:"server"`
	Command   string    `json:"command"`
	CreatedBy core.Ref  `json:"created_by"`
	CreatedAt time.Time `json:"created_at"`
}

// Rules returns the rules in force, newest first.
func (s *Service) Rules(ctx context.Context) ([]RuleView, error) {
	rows, err := s.repo.Rules(ctx)
	list := make([]RuleView, len(rows))
	for i, r := range rows {
		text, _ := command(r.Argv)
		list[i] = RuleView{r.ID, core.Ref{ID: r.ServerID, Name: r.ServerName}, text, core.Ref{ID: r.CreatedByID, Name: r.CreatedByName}, r.CreatedAt}
	}
	return list, err
}

// RevokeRule ends a rule at once, because every call is signed here.
func (s *Service) RevokeRule(ctx context.Context, id uuid.UUID) error {
	rule, err := s.repo.RevokeRule(ctx, id, time.Now())
	if err != nil {
		return err
	}
	text, _ := command(rule.Argv)
	s.audit.Record(ctx, audit.Entry{Action: "sudo.rule_revoke", Server: core.Ref{ID: rule.ServerID, Name: rule.ServerName},
		Details: map[string]any{"rule_id": rule.ID, "command": text}})
	return nil
}

// SudoConfirmation is the setting that everyone shares.
func (s *Service) SudoConfirmation(ctx context.Context) (string, error) {
	return s.repo.SudoConfirmation(ctx)
}

// SetSudoConfirmation changes the setting if it is still from.
func (s *Service) SetSudoConfirmation(ctx context.Context, from, to string) error {
	if !slices.Contains(levels, to) {
		return core.NewError(http.StatusBadRequest, "validation_error", "Pengaturan tidak dikenal")
	}
	ok, err := s.repo.SetSudoConfirmation(ctx, from, to)
	if err != nil {
		return err
	}
	if !ok {
		return core.Conflict("confirmation_expired", "Pengaturan ini sudah diubah orang lain")
	}
	s.audit.Record(ctx, audit.Entry{Action: "settings.update", Details: map[string]any{"field": "sudo_confirmation", "from": from, "to": to}})
	return nil
}

var levels = []string{ConfirmOff, ConfirmBasic, ConfirmMFA}

// Halt denies every pending request in the name of the person in ctx. Together with the
// checks of emergency it stops all sudo, also from sessions of people: where a request
// says it came from is only a hint, so no exception can depend on it.
func (s *Service) Halt(ctx context.Context) error {
	ids, err := s.repo.Pending(ctx)
	for _, id := range ids {
		if _, e := s.Deny(ctx, id); e != nil && core.ErrorCode(e) != "already_decided" {
			err = errors.Join(err, e)
		}
	}
	return err
}

// Halted is empty: requests are not sessions.
func (s *Service) Halted(context.Context) []emergency.Item { return nil }

// Stronger returns the stronger of two levels.
func Stronger(a, b string) string {
	if slices.Index(levels, a) > slices.Index(levels, b) {
		return a
	}
	return b
}

// Start ends requests whose time is over, until ctx does.
func (s *Service) Start(ctx context.Context) {
	core.Background.Go("Expiring sudo requests failed", func() {
		ticker := time.NewTicker(5 * time.Second)
		defer ticker.Stop()
		for {
			s.expire(ctx)
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	})
}

func (s *Service) expire(ctx context.Context) {
	ids, err := s.repo.Expire(ctx, time.Now())
	if err != nil {
		if ctx.Err() == nil {
			slog.Error("Expiring sudo requests failed", "error", err)
		}
		return
	}
	for _, id := range ids {
		s.answer(id)
		row, err := s.changed(ctx, id)
		if err != nil {
			if !errors.Is(err, core.ErrNotFound) {
				slog.Error("Reading an expired sudo request failed", "error", err)
			}
			continue
		}
		// Nobody did this, also when a person's click noticed it.
		s.record(core.WithActor(ctx, core.Ref{}), "sudo.expire", audit.Failed, row, nil)
	}
}
