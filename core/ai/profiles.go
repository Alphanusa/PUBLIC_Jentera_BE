package ai

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"golang.org/x/crypto/ssh"

	"github.com/alphanusa/public_jentera_be/core"
	"github.com/alphanusa/public_jentera_be/core/audit"
	"github.com/alphanusa/public_jentera_be/core/server"
)

// profile is an account that a person set up on their own computer and lets this Jentera
// use, as its agent describes it.
type profile struct {
	ID       uuid.UUID `json:"-"`
	Provider string    `json:"provider"`
	Name     string    `json:"name"`
	Own      bool      `json:"own"` // the login that the program had without Jentera
	Note     string    `json:"note"`
	AskFirst bool      `json:"ask_first"`
}

// maxProfiles is how many a computer can have here.
const maxProfiles = 50

// profiles asks a computer which profiles this Jentera may use, the preferred first. An
// agent from before there were profiles does not know: ok is false then.
func profiles(ctx context.Context, conn *server.Conn) (list []profile, ok bool, err error) {
	out, err := server.Agent(ctx, conn, "jentera-ai-profiles", nil)
	var exit *ssh.ExitError
	if errors.As(err, &exit) && exit.ExitStatus() == 127 {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	var answer struct {
		Profiles []struct {
			ID string `json:"id"`
			profile
		} `json:"profiles"`
	}
	if err := json.Unmarshal([]byte(out), &answer); err != nil {
		return nil, false, err
	}
	clean := func(text string, most int) string {
		runes := []rune(strings.TrimSpace(strings.ToValidUTF8(strings.ReplaceAll(text, "\x00", ""), "")))
		return string(runes[:min(len(runes), most)])
	}
	for _, told := range answer.Profiles {
		p := told.profile
		p.ID, err = uuid.Parse(told.ID)
		p.Name, p.Note = clean(p.Name, 50), clean(p.Note, MaxNote)
		if err == nil && p.Name != "" && (p.Provider == Codex || p.Provider == Claude) && len(list) < maxProfiles {
			list = append(list, p)
		}
	}
	return list, true, nil
}

// manage takes over what a computer says about its profiles, and reports whether it
// manages them.
func (s *Service) manage(ctx context.Context, conn *server.Conn, serverID uuid.UUID) (bool, error) {
	if !conn.Agent {
		return false, nil
	}
	list, ok, err := profiles(ctx, conn)
	if err != nil || !ok {
		return false, err
	}
	return true, s.sync(ctx, serverID, list)
}

// sync makes the accounts of a computer the profiles that a person there lets this Jentera
// use. The computer decides which there are, their order, and their rules. What it took
// back stays here, switched off, because its settings and history are still of use.
func (s *Service) sync(ctx context.Context, serverID uuid.UUID, list []profile) error {
	accounts, err := s.repo.Accounts(ctx)
	if err != nil {
		return err
	}
	installs, err := s.repo.Installs(ctx, uuid.Nil, serverID)
	if err != nil {
		return err
	}
	owner, err := s.servers.Owner(ctx, serverID)
	if err != nil {
		return err
	}
	machine, err := s.servers.Name(ctx, serverID)
	if err != nil {
		return err
	}
	was, now, managed := []uuid.UUID{}, []uuid.UUID{}, map[uuid.UUID]bool{}
	for i := range accounts {
		a := &accounts[i]
		if a.MachineID == nil || *a.MachineID != serverID {
			continue
		}
		managed[a.ID] = true
		if a.ProfileID == nil { // from before the computer managed it
			a.ProfileID = &a.ID
			if err := s.repo.UpdateAccount(ctx, a, "profile_id"); err != nil {
				return err
			}
		}
	}
	for _, p := range list {
		n := slices.IndexFunc(accounts, func(a AccountRecord) bool {
			if !managed[a.ID] || a.Provider != p.Provider || (a.Kind == KindBuiltin) != p.Own {
				return false
			}
			return p.Own || *a.ProfileID == p.ID
		})
		label := p.Name
		if p.Own {
			label = "Bawaan " + machine
		}
		if n < 0 {
			row := AccountRecord{ID: core.NewID(), Provider: p.Provider, Label: label, Kind: KindSubscription, Note: p.Note, AskFirst: p.AskFirst, MachineID: &serverID,
				ProfileID: &p.ID, MaxSessions: 1, Models: []Model{}, CreatedAt: time.Now()}
			if p.Own {
				row.Kind = KindBuiltin
			}
			if owner != nil {
				row.OwnerID, row.OwnerName = &owner.ID, &owner.Name
			}
			if err := s.repo.CreateAccount(ctx, &row); err != nil {
				return err
			}
			s.record(ctx, "ai_account.create", &row, map[string]any{"provider": row.Provider, "kind": row.Kind, "server_ids": []uuid.UUID{serverID}})
			accounts, managed[row.ID] = append(accounts, row), true
			n = len(accounts) - 1
		} else if a := &accounts[n]; a.Label != label || a.Note != p.Note || a.AskFirst != p.AskFirst {
			a.Label, a.Note, a.AskFirst = label, p.Note, p.AskFirst
			if err := s.repo.UpdateAccount(ctx, a, "label", "note", "ask_first"); err != nil {
				return err
			}
			s.record(ctx, "ai_account.update", a, map[string]any{"label": label, "note": p.Note, "ask_first": p.AskFirst})
		}
		if !slices.Contains(now, accounts[n].ID) {
			now = append(now, accounts[n].ID)
		}
	}
	for _, i := range installs {
		if !i.Enabled {
			continue
		}
		was = append(was, i.AccountID)
		if !managed[i.AccountID] { // chosen in this Jentera, for this computer too
			now = append(now, i.AccountID)
		}
	}
	if slices.Equal(was, now) {
		return nil
	}
	if err := s.repo.SetAccounts(ctx, serverID, now); err != nil {
		return err
	}
	s.audit.Record(ctx, audit.Entry{Action: "server.ai_accounts", Server: core.Ref{ID: serverID, Name: machine}, Details: map[string]any{"account_ids": now}})
	for _, id := range was {
		if !slices.Contains(now, id) {
			s.Changed(ctx, id)
		}
	}
	return nil
}
