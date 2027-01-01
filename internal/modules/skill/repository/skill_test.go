package repository

import (
	"context"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"

	"github.com/alphanusa/public_jentera_be/core"
	"github.com/alphanusa/public_jentera_be/core/ai"
	"github.com/alphanusa/public_jentera_be/core/audit"
	"github.com/alphanusa/public_jentera_be/core/skill"
	"github.com/alphanusa/public_jentera_be/internal/common/pgtest"
	auditrepo "github.com/alphanusa/public_jentera_be/internal/modules/audit/repository"
)

func TestSkills(t *testing.T) {
	db := pgtest.Pool(t)
	user := core.Ref{ID: core.NewID(), Name: "Dana"}
	t.Cleanup(func() {
		for _, of := range []string{"skill.skills WHERE owner_id", "audit.logs WHERE actor_id"} {
			if err := db.Exec("DELETE FROM "+of+" = ?", user.ID).Error; err != nil {
				t.Error(err)
			}
		}
	})
	told := []string{}
	skills := skill.New(New(db), audit.New(auditrepo.New(db)), core.NewEvents(), func(_ context.Context, owner uuid.UUID, r *skill.Record) {
		if owner == user.ID {
			told = append(told, r.Name)
		}
	})
	ctx := core.WithActor(context.Background(), user)
	byAI := core.WithVia(ctx, core.Via{Connection: core.Ref{ID: core.NewID(), Name: "ChatGPT"}, Chat: &core.Ref{ID: core.NewID(), Name: "Toko"}})
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	fails := func(err error, code string) {
		t.Helper()
		if core.ErrorCode(err) != code {
			t.Errorf("error = %v, want %s", err, code)
		}
	}
	// gets returns what an agent gets, with a star for the skills that it reads first, and
	// names those of which it gets only the name.
	named := ""
	gets := func(owner uuid.UUID, chosen ...string) string {
		t.Helper()
		list, err := skills.ForAgent(ctx, owner, chosen)
		must(err)
		names := []string{}
		named = ""
		for _, s := range list {
			if len(s.Files) == 0 {
				named += s.Name + " "
				continue
			}
			name := s.Name
			if s.Always {
				name += "*"
			}
			for _, f := range s.Files {
				name += " " + f.Path + "=" + string(f.Data)
				if f.Run {
					name += "!"
				}
			}
			names = append(names, name)
		}
		return strings.Join(names, ", ")
	}
	guide := func(text string, files ...skill.File) skill.Content { return skill.Content{Text: text, Files: files} }

	pony, err := skills.Create(ctx, skill.Input{Name: "ponytail", About: " Kode\n sederhana ", Worker: skill.Chosen, Content: guide("satu\r\n", skill.File{Path: "scripts/periksa", Data: []byte("#!/bin/sh\necho ok\n")}, skill.File{Path: "logo.png", Data: []byte{0x89, 0}})})
	must(err)
	if pony.About != "Kode sederhana" || pony.Content.Text != "satu" || !pony.Active || !pony.Enabled || !pony.Scripts {
		t.Errorf("stored %+v", pony)
	}
	pony, err = skills.Get(ctx, user.ID, pony.ID)
	must(err)
	if f := pony.Content.Files; len(f) != 2 || f[0].Path != "logo.png" || string(f[0].Data) != "\x89\x00" || f[1].Text != "#!/bin/sh\necho ok\n" || f[1].Data != nil {
		t.Errorf("files = %+v", f)
	}
	_, err = skills.Create(ctx, skill.Input{Name: "caveman", About: "Singkat", Worker: skill.Always, Content: guide("dua")})
	must(err)
	_, err = skills.Create(ctx, skill.Input{Name: "khusus", About: "Leader", Worker: skill.Never, Leader: true, Content: guide("tiga")})
	must(err)
	_, err = skills.Create(ctx, skill.Input{Name: "ponytail", About: "x", Worker: skill.Chosen, Content: guide("x")})
	fails(err, "name_taken")
	for _, in := range []skill.Input{{Name: "../x", About: "x", Worker: skill.Chosen, Content: guide("x")}, {Name: "x", Worker: skill.Chosen, Content: guide("x")}, {Name: "x", About: "x", Worker: skill.Chosen},
		{Name: "x", About: "x", Content: guide("x")}, {Name: "x", About: strings.Repeat("x", 1025), Worker: skill.Chosen, Content: guide("x")},
		{Name: "x", About: "x", Worker: skill.Chosen, Content: guide(strings.Repeat("x", skill.MaxText+1))},
		{Name: "x", About: "x", Worker: skill.Chosen, Content: guide("x", skill.File{Path: "a", Text: strings.Repeat("x", 2<<20)})}} {
		_, err = skills.Create(ctx, in)
		fails(err, "validation_error")
	}
	for _, paths := range [][]string{{"../x"}, {"/etc/passwd"}, {"a/../../x"}, {"a\\x"}, {"C:x"}, {"a/."}, {"a./x"}, {"SKILL.md"}, {"skill.md/x"}, {"a", "A"}, {"a", "a/b"}, {""}} {
		in := skill.Input{Name: "x", About: "x", Worker: skill.Chosen, Content: guide("x")}
		for _, p := range paths {
			in.Content.Files = append(in.Content.Files, skill.File{Path: p})
		}
		_, err = skills.Create(ctx, in)
		fails(err, "validation_error")
	}

	// An agent gets what was chosen for it and what every agent gets, and nothing else.
	const caveman, ponytail = "caveman* SKILL.md=dua", "ponytail SKILL.md=satu logo.png=\x89\x00 scripts/periksa=#!/bin/sh\necho ok\n!"
	if got := gets(user.ID); got != caveman || named != "khusus ponytail " {
		t.Errorf("without a choice: %s, and the names %s", got, named)
	}
	if got := gets(user.ID, "ponytail", "khusus", "hilang"); got != caveman+", "+ponytail {
		t.Errorf("with a choice: %q", got)
	}
	if got := gets(core.NewID(), "ponytail"); got != "" {
		t.Errorf("somebody else gets %s", got)
	}
	must(skills.Check(ctx, user.ID, []string{"ponytail", "caveman"}))
	fails(skills.Check(ctx, user.ID, []string{"khusus"}), "unknown_skill")

	// One that is off is not there for AI, but stays as it is.
	_, err = skills.Enable(ctx, user.ID, pony.ID, false)
	must(err)
	if got := gets(user.ID, "ponytail"); got != caveman || named != "khusus " {
		t.Errorf("one that is off: %s, and the names %s", got, named)
	}
	fails(skills.Check(ctx, user.ID, []string{"ponytail"}), "unknown_skill")
	_, err = skills.Propose(byAI, user.ID, skill.Change{Name: "ponytail", Text: "lain", Reason: "x"})
	fails(err, "skill_off")
	_, err = skills.Enable(ctx, user.ID, pony.ID, true)
	must(err)
	if got := gets(user.ID, "ponytail"); got != caveman+", "+ponytail {
		t.Errorf("on again: %q", got)
	}

	// What a chat writes counts only after the person agreed.
	made, err := skills.Propose(byAI, user.ID, skill.Change{Name: "commit", About: "Pesan commit", Text: "empat", Reason: "sering diulang", Files: []skill.File{{Path: "a.sh", Text: "1"}, {Path: "b.md", Text: "2"}}})
	must(err)
	if made.Active || made.Scripts || made.Proposal.Worker != skill.Chosen || !made.Proposal.Scripts || made.Proposal.Chat.Name != "Toko" || strings.Join(told, " ") != "commit" {
		t.Errorf("proposed %+v, told %v", made, told)
	}
	if got := gets(user.ID, "commit"); got != caveman {
		t.Errorf("before the person agreed: %s", got)
	}
	fails(skills.Check(ctx, user.ID, []string{"commit"}), "unknown_skill")
	// It goes on from what it proposed.
	_, err = skills.Propose(byAI, user.ID, skill.Change{Name: "commit", Reason: "x", Files: []skill.File{{Path: "b.md", Text: "3"}}, Remove: []string{"a.sh"}})
	must(err)
	commit, err := skills.Get(ctx, user.ID, made.ID)
	must(err)
	if p := commit.Proposed; p == nil || p.Text != "empat" || len(p.Files) != 1 || p.Files[0].Text != "3" || commit.Proposal.Scripts || commit.Content.Text != "" {
		t.Fatalf("proposed again %+v", commit)
	}
	commit, err = skills.Update(ctx, user.ID, commit.ID, skill.Input{Name: "commit", About: commit.Proposal.About, Worker: commit.Proposal.Worker, Content: *commit.Proposed})
	must(err)
	if !commit.Active || commit.Proposal != nil || commit.Proposed != nil || gets(user.ID, "commit") != caveman+", commit SKILL.md=empat b.md=3" {
		t.Errorf("after the person agreed: %+v", commit)
	}
	_, err = skills.Propose(byAI, user.ID, skill.Change{Name: "caveman", Text: "baru", Reason: "kurang singkat"})
	must(err)
	list, err := skills.List(ctx, user.ID)
	must(err)
	if len(list) != 4 || list[0].Name != "caveman" || list[0].Proposal == nil || list[0].Proposal.Worker != skill.Always || list[0].Proposal.About != "Singkat" {
		t.Fatalf("skills = %+v", list)
	}
	if got := gets(user.ID); got != caveman {
		t.Errorf("a change that nobody agreed to: %s", got)
	}
	must(skills.Reject(ctx, user.ID, list[0].ID))
	fails(skills.Reject(ctx, user.ID, list[0].ID), "no_proposal")
	if got := gets(user.ID); got != caveman {
		t.Errorf("after a no: %s", got)
	}
	gone, err := skills.Propose(byAI, user.ID, skill.Change{Name: "tidak-jadi", About: "x", Text: "x", Reason: "x"})
	must(err)
	must(skills.Reject(ctx, user.ID, gone.ID))

	// An agent writes folders, and its leader learns what became of each.
	session := core.NewID()
	writes := func(session uuid.UUID, got []string, folders ...ai.Skill) string {
		return skills.FromAgent(byAI, user.ID, &ai.RunRecord{Provider: ai.Claude, SessionID: &session, SessionName: "Rilis"}, got, folders)
	}
	folder := func(name, text string, more ...ai.SkillFile) ai.Skill {
		return ai.Skill{Name: name, Files: append(more, ai.SkillFile{Path: "SKILL.md", Data: []byte(text)})}
	}
	wait := func(name string) string {
		return "Skill " + name + " dari worker ini menunggu persetujuan user di halaman Skill."
	}
	deploy := folder("deploy", "---\r\nname: deploy\ndescription: >-\n  Cara\n  rilis\ncompatibility: 'Docker'\nreason: \"Sulit \\\"ditemukan\\\"\"\n---\nlima\n", ai.SkillFile{Path: "a.sh", Data: []byte("1")})
	if note := writes(session, nil, deploy, folder("caveman", "x"), folder("Salah", "x")); !strings.HasPrefix(note, wait("deploy")+" Skill caveman dari worker ini tidak diusulkan: Skill itu sudah ada") || !strings.Contains(note, "Skill Salah dari worker ini tidak diusulkan: Nama skill") {
		t.Errorf("note = %s", note)
	}
	find := func(name string) *skill.Detail {
		t.Helper()
		list, err := skills.List(ctx, user.ID)
		must(err)
		at := slices.IndexFunc(list, func(s skill.Skill) bool { return s.Name == name })
		if at < 0 {
			t.Fatalf("there is no %s", name)
		}
		one, err := skills.Get(ctx, user.ID, list[at].ID)
		must(err)
		return one
	}
	one := find("deploy")
	if p := one.Proposal; one.Active || p.About != "Cara rilis" || p.Needs != "Docker" || p.Reason != `Sulit "ditemukan"` || p.Agent == nil || p.Agent.Session.ID != session || p.Agent.Provider != ai.Claude || p.Chat.Name != "Toko" || one.Proposed.Text != "lima" || len(one.Proposed.Files) != 1 {
		t.Errorf("an agent proposed %+v with %+v", p, one.Proposed)
	}
	if note := writes(session, nil, folder("deploy", "enam")); note != wait("deploy") || find("deploy").Proposed.Text != "enam" || find("deploy").Proposal.About != "Cara rilis" {
		t.Errorf("the same agent again: %s", note)
	}
	if note := writes(core.NewID(), nil, folder("deploy", "x")); !strings.Contains(note, "tidak diusulkan: Sudah ada usulan lain") {
		t.Errorf("another agent: %s", note)
	}
	must(skills.Reject(ctx, user.ID, one.ID))
	if note := writes(session, []string{"caveman"}, folder("caveman", "tujuh")); note != wait("caveman") || find("caveman").Content.Text != "dua" || find("caveman").Proposal.About != "Singkat" {
		t.Errorf("a skill that it got: %s", note)
	}
	must(skills.Reject(ctx, user.ID, find("caveman").ID))

	// An editor saves several files of a skill at once, and none may undo another.
	_, v1, err := skills.File(ctx, user.ID, pony.ID, "SKILL.md")
	must(err)
	script, v2, err := skills.File(ctx, user.ID, pony.ID, "scripts/periksa")
	must(err)
	if string(script) != "#!/bin/sh\necho ok\n" {
		t.Errorf("the script = %q", script)
	}
	var saving sync.WaitGroup
	for path, match := range map[string]string{"SKILL.md": v1, "scripts/periksa": v2} {
		saving.Go(func() {
			if _, err := skills.SaveFile(ctx, user.ID, pony.ID, path, []byte("baru "+path+"\n"), match); err != nil {
				t.Error(err)
			}
		})
	}
	saving.Wait()
	if got := gets(user.ID, "ponytail"); got != caveman+", ponytail SKILL.md=baru SKILL.md logo.png=\x89\x00 scripts/periksa=baru scripts/periksa\n" {
		t.Errorf("after the editor: %q", got)
	}
	_, err = skills.SaveFile(ctx, user.ID, pony.ID, "SKILL.md", []byte("lama"), v1)
	fails(err, "file_changed")
	_, err = skills.SaveFile(ctx, user.ID, pony.ID, "SKILL.md", nil, "*")
	fails(err, "validation_error")
	if _, err = skills.SaveFile(ctx, user.ID, pony.ID, "tidak-ada", nil, "*"); err != core.ErrNotFound {
		t.Errorf("a file that is not there: %v", err)
	}
	version, err := skills.SaveFile(ctx, user.ID, pony.ID, "SKILL.md", []byte("timpa"), "*")
	must(err)
	if _, now, err := skills.File(ctx, user.ID, pony.ID, "SKILL.md"); err != nil || now != version {
		t.Errorf("the version is %s, told %s, %v", now, version, err)
	}

	other := core.NewID()
	_, err = skills.Update(ctx, other, pony.ID, skill.Input{Name: "ponytail", About: "x", Worker: skill.Always, Content: guide("x")})
	_, err2 := skills.Get(ctx, other, pony.ID)
	_, err3 := skills.Enable(ctx, other, pony.ID, false)
	_, _, err4 := skills.File(ctx, other, pony.ID, "SKILL.md")
	_, err5 := skills.SaveFile(ctx, other, pony.ID, "SKILL.md", []byte("x"), "*")
	for _, err := range []error{err, err2, err3, err4, err5, skills.Reject(ctx, other, pony.ID), skills.Delete(ctx, other, pony.ID)} {
		if err != core.ErrNotFound {
			t.Errorf("somebody else reached it: %v", err)
		}
	}
	must(skills.Delete(ctx, user.ID, pony.ID))
	if list, err = skills.List(ctx, user.ID); err != nil || len(list) != 3 {
		t.Errorf("left are %+v, %v", list, err)
	}
}
