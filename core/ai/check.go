package ai

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/alphanusa/public_jentera_be/core"
	"github.com/alphanusa/public_jentera_be/core/permission"
	"github.com/alphanusa/public_jentera_be/core/server"
)

const (
	checkTimeout = time.Minute
	// recheck is how often every connected server is looked at.
	recheck = 6 * time.Hour
	// atOnce is how many programs are asked on one connection. sshd allows ten.
	atOnce = 4
	// keepModels is how long a list of models is used.
	keepModels = time.Hour
	// limitsTimeout is how long Claude Code may take to tell the limits of an account.
	limitsTimeout = 15 * time.Second
	// keepLimits is how long it is not asked again. Anthropic refuses whoever asks too often.
	keepLimits = time.Minute
)

// Start takes up the runs of the previous process, and looks at the servers from time to
// time until ctx ends. Call it before the servers connect.
func (s *Service) Start(ctx context.Context) error {
	s.ctx = ctx
	active := true
	runs, err := s.repo.Runs(ctx, RunFilter{Active: &active}, 1000)
	if err != nil {
		return err
	}
	for i := range runs {
		if runs[i].SessionID == nil { // Jentera ended before its terminal was open
			if err := s.repo.DeleteRun(ctx, runs[i].ID); err != nil {
				return err
			}
			continue
		}
		s.watch(runs[i].ServerID)
	}
	core.Background.Go("Checking the AI accounts failed", func() {
		tick := time.NewTicker(recheck)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
				servers, err := s.servers.List(ctx)
				if err != nil {
					slog.Error("Checking the AI accounts failed", "error", err)
				}
				for _, v := range servers {
					if v.Status == server.StatusConnected {
						s.Connected(ctx, v.ID)
					}
				}
			}
		}
	})
	return nil
}

// Connected looks for the programs and logins on a server that is connected.
func (s *Service) Connected(ctx context.Context, id uuid.UUID) {
	if err := s.look(ctx, id, uuid.Nil); err != nil && ctx.Err() == nil {
		slog.Warn("Looking for Codex and Claude Code failed", "server_id", id, "error", err)
	}
}

// checkSoon checks an account in the background.
func (s *Service) checkSoon(id uuid.UUID) {
	core.Background.Go("Checking an AI account failed", func() {
		if err := s.checkAccount(s.ctx, id); err != nil && s.ctx.Err() == nil {
			slog.Warn("Checking an AI account failed", "account_id", id, "error", err)
		}
	})
}

// Check asks the programs on every connected server of an account who is logged in.
func (s *Service) Check(ctx context.Context, v Viewer, id uuid.UUID) (*Account, error) {
	if _, err := s.repo.Account(ctx, id); err != nil {
		return nil, err
	}
	if err := s.checkAccount(ctx, id); err != nil {
		slog.Warn("Checking an AI account failed", "account_id", id, "error", err)
	}
	return s.Get(ctx, v, id)
}

func (s *Service) checkAccount(ctx context.Context, id uuid.UUID) error {
	installs, err := s.repo.Installs(ctx, id, uuid.Nil)
	if err != nil {
		return err
	}
	var wg sync.WaitGroup
	failures := make([]error, len(installs))
	for i := range installs {
		if installs[i].Enabled && s.servers.Connected(installs[i].ServerID) {
			wg.Go(func() { failures[i] = s.look(ctx, installs[i].ServerID, id) })
		}
	}
	wg.Wait()
	s.Changed(ctx, id)
	return errors.Join(failures...)
}

// lock makes sure that a server is looked at by one at a time.
func (s *Service) lock(id uuid.UUID) (unlock func()) {
	s.mu.Lock()
	m := s.checking[id]
	if m == nil {
		m = new(sync.Mutex)
		s.checking[id] = m
	}
	s.mu.Unlock()
	m.Lock()
	return m.Unlock
}

// look checks one account of a server, or with a zero id all of them, and then also
// whether a person has logins of their own there.
func (s *Service) look(ctx context.Context, serverID, accountID uuid.UUID) error {
	defer s.lock(serverID)()
	ctx, cancel := context.WithTimeout(ctx, checkTimeout)
	defer cancel()
	conn, err := s.servers.Dial(ctx, serverID)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()
	found, err := lookAt(ctx, conn, conn.Platform)
	if err != nil {
		return err
	}
	if err := s.savePrograms(ctx, serverID, found); err != nil {
		return err
	}
	if accountID == uuid.Nil {
		managed, err := s.manage(ctx, conn, serverID)
		if err == nil && !managed {
			err = s.discover(ctx, conn, serverID, found)
		}
		if err != nil {
			return err
		}
	}
	installs, err := s.repo.Installs(ctx, accountID, serverID)
	if err != nil {
		return err
	}
	slots := make(chan struct{}, atOnce)
	var wg sync.WaitGroup
	failures := make([]error, len(installs))
	for i := range installs {
		wg.Go(func() {
			slots <- struct{}{}
			defer func() { <-slots }()
			account, err := s.repo.Account(ctx, installs[i].AccountID)
			if err == nil {
				err = s.checkInstall(ctx, conn, found, account, &installs[i])
			}
			if failures[i] = err; err == nil && accountID == uuid.Nil {
				s.Changed(ctx, account.ID)
			}
		})
	}
	wg.Wait()
	return errors.Join(failures...)
}

func (s *Service) savePrograms(ctx context.Context, serverID uuid.UUID, found *survey) error {
	for _, provider := range []string{Codex, Claude} {
		p := found.programs[provider]
		if err := s.repo.SaveProgram(ctx, &ProgramRecord{ServerID: serverID, Provider: provider, Path: p.path, Version: p.version, Home: found.home, CheckedAt: time.Now()}); err != nil {
			return err
		}
	}
	return nil
}

// checkInstall asks the program about one account and stores the answer. An error means
// that nothing could be stored; a program that does not answer is a status.
func (s *Service) checkInstall(ctx context.Context, conn *server.Conn, found *survey, a *AccountRecord, i *InstallRecord) error {
	now := time.Now()
	i.CheckedAt = &now
	was := i.Status
	st, err := s.ask(ctx, conn, found, a)
	switch {
	case err != nil:
		slog.Warn("An AI program did not say who is logged in", "server_id", i.ServerID, "account_id", a.ID, "error", err)
		i.Status = Unknown
	case st == nil:
		i.Status = CLIMissing
	case !st.loggedIn:
		i.Email, i.Method, i.ExpiresAt, i.KeyLast4 = nil, nil, nil, nil
		if i.Status = LoggedOut; was == LoggedIn || was == OtherAccount || was == Expired {
			i.Status = Expired
		}
	default:
		i.Email, i.Method, i.ExpiresAt = st.email, &st.method, st.expiresAt
		if st.method != MethodAPIKey {
			i.KeyLast4 = nil
		}
		columns := []string{}
		if st.email != nil && (a.Email == "" || a.MachineID != nil) && a.Email != *st.email {
			a.Email, columns = *st.email, append(columns, "email")
		}
		if i.Status = LoggedIn; !a.matches(i) {
			i.Status = OtherAccount
		} else {
			if st.plan != nil {
				a.Plan, columns = st.plan, append(columns, "plan")
			}
			if a.Provider == Claude && st.method == MethodBrowser { // a token may not read the limits
				st.limits = s.claudeLimits(ctx, conn, found.programs[Claude].of(found.home, a), a.ID)
			}
			if st.limits != nil {
				a.Limits, columns = st.limits, append(columns, "limits")
			}
		}
		if len(columns) > 0 {
			if err := s.repo.UpdateAccount(ctx, a, columns...); err != nil {
				return err
			}
		}
	}
	return s.repo.SaveInstall(ctx, i, "status", "email", "method", "expires_at", "key_last4", "checked_at")
}

// claudeLimits returns nil when the limits are not known. The servers of an account are
// checked together and all know the same limits, so only the first one is asked.
func (s *Service) claudeLimits(ctx context.Context, conn Runner, p program, id uuid.UUID) *Limits {
	s.mu.Lock()
	recent := time.Since(s.asked[id]) < keepLimits
	if !recent {
		s.asked[id] = time.Now()
	}
	s.mu.Unlock()
	if recent {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, limitsTimeout)
	defer cancel()
	limits, err := p.claudeLimits(ctx, conn)
	if err != nil {
		slog.Warn("Claude Code did not tell the limits", "account_id", id, "error", err)
		s.mu.Lock()
		delete(s.asked, id) // another server may answer
		s.mu.Unlock()
	}
	return limits
}

// matches reports whether the login is not known to be of somebody else.
func (a *AccountRecord) matches(i *InstallRecord) bool {
	return a.Email == "" || i.Email == nil || strings.EqualFold(a.Email, *i.Email)
}

// ask returns nil without an error when the program is missing.
func (s *Service) ask(ctx context.Context, conn *server.Conn, found *survey, a *AccountRecord) (*state, error) {
	p, ok := found.programs[a.Provider]
	if !ok {
		return nil, nil
	}
	f, made := found.folders[a.folder()]
	if a.Kind == KindBuiltin {
		made = found.own[a.Provider]
	}
	if !made { // asking would make it
		return &state{}, nil
	}
	return p.of(found.home, a).status(ctx, conn, f)
}

// compare looks at the known emails again after the email of the account changed.
func (s *Service) compare(ctx context.Context, a *AccountRecord) error {
	installs, err := s.repo.Installs(ctx, a.ID, uuid.Nil)
	if err != nil {
		return err
	}
	for n := range installs {
		i := &installs[n]
		if i.Status != LoggedIn && i.Status != OtherAccount {
			continue
		}
		if i.Status = LoggedIn; !a.matches(i) {
			i.Status = OtherAccount
		}
		if err := s.repo.SaveInstall(ctx, i, "status"); err != nil {
			return err
		}
	}
	return nil
}

// discover makes an account of a login that was on the server already. Only who added the
// server may use it, and Jentera never changes that login.
func (s *Service) discover(ctx context.Context, conn *server.Conn, serverID uuid.UUID, found *survey) error {
	accounts, err := s.repo.Accounts(ctx)
	if err != nil {
		return err
	}
	for provider, p := range found.programs {
		if !found.own[provider] || slices.ContainsFunc(accounts, func(a AccountRecord) bool {
			return a.Provider == provider && a.Kind == KindBuiltin && *a.MachineID == serverID
		}) {
			continue
		}
		st, err := p.status(ctx, conn, folder{})
		if err != nil || !st.loggedIn {
			continue // a program that is not set up; nothing to use yet
		}
		name, err := s.servers.Name(ctx, serverID)
		if err != nil {
			return err
		}
		owner, err := s.servers.Owner(ctx, serverID)
		if err != nil {
			return err
		}
		row := &AccountRecord{ID: core.NewID(), Provider: provider, Label: "Bawaan " + name, Kind: KindBuiltin, MachineID: &serverID, MaxSessions: 1, Models: []Model{}, CreatedAt: time.Now()}
		if owner != nil {
			row.OwnerID, row.OwnerName = &owner.ID, &owner.Name
		}
		if err := s.repo.CreateAccount(ctx, row); err != nil {
			return err
		}
		if err := s.repo.SetServers(ctx, row.ID, []uuid.UUID{serverID}); err != nil {
			return err
		}
		s.record(ctx, "ai_account.create", row, map[string]any{"provider": provider, "kind": KindBuiltin, "server_ids": []uuid.UUID{serverID}})
	}
	return nil
}

// Models returns the models that the program offers for an account, from a server where
// it is, and when they were read.
func (s *Service) Models(ctx context.Context, id uuid.UUID, refresh bool) ([]CLIModel, *time.Time, error) {
	account, err := s.repo.Account(ctx, id)
	if err != nil {
		return nil, nil, err
	}
	installs, err := s.repo.Installs(ctx, id, uuid.Nil)
	if err != nil {
		return nil, nil, err
	}
	var best *ProgramRecord
	for _, i := range installs {
		programs, err := s.repo.Programs(ctx, i.ServerID)
		if err != nil {
			return nil, nil, err
		}
		for k := range programs {
			p := &programs[k]
			if p.Provider != account.Provider || p.Path == "" {
				continue
			}
			connected := s.servers.Connected(p.ServerID)
			if connected && (refresh || p.ModelsAt == nil || time.Since(*p.ModelsAt) > keepModels) {
				if err := s.readModels(ctx, p, account); err != nil {
					slog.Warn("Reading the models failed", "server_id", p.ServerID, "provider", p.Provider, "error", err)
				}
			}
			if p.ModelsAt != nil && (best == nil || p.ModelsAt.After(*best.ModelsAt)) {
				best = p
			}
		}
		if best != nil && time.Since(*best.ModelsAt) < keepModels {
			break
		}
	}
	if best != nil {
		return best.Models, best.ModelsAt, nil
	}
	if account.Provider == Claude {
		return []CLIModel{{"opus", "Opus", "", []string{}}, {"sonnet", "Sonnet", "", []string{}}, {"haiku", "Haiku", "", []string{}}}, nil, nil
	}
	return []CLIModel{}, nil, nil
}

func (s *Service) readModels(ctx context.Context, r *ProgramRecord, a *AccountRecord) error {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	conn, err := s.servers.Dial(ctx, r.ServerID)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()
	p := program{provider: r.Provider, path: r.Path, version: r.Version, platform: conn.Platform}.of(r.Home, a)
	if err := p.prepare(ctx, conn); err != nil {
		return err
	}
	models, err := p.models(ctx, conn)
	if err != nil {
		return err
	}
	now := time.Now()
	r.Models, r.ModelsAt = models, &now
	return s.repo.SaveProgram(ctx, r)
}

// may is who may start or end logins.
func (s *Service) may(ctx context.Context, v Viewer, id, serverID uuid.UUID) (*AccountRecord, *InstallRecord, error) {
	account, err := s.own(ctx, v, id)
	if err != nil {
		return nil, nil, err
	}
	if account.ProfileID != nil {
		return nil, nil, errManaged
	}
	if account.Kind == KindBuiltin {
		return nil, nil, errBuiltin
	}
	install, err := s.repo.Install(ctx, id, serverID)
	if errors.Is(err, core.ErrNotFound) {
		return nil, nil, errNotAllowed
	}
	return account, install, err
}

// Logout removes the login, token, or key of an account from one server.
func (s *Service) Logout(ctx context.Context, v Viewer, id, serverID uuid.UUID) (*Account, error) {
	account, install, err := s.may(ctx, v, id, serverID)
	if err != nil {
		return nil, err
	}
	if err := s.logout(ctx, account, install); err != nil {
		return nil, err
	}
	s.Changed(ctx, id)
	return s.Get(ctx, v, id)
}

func (s *Service) logout(ctx context.Context, account *AccountRecord, install *InstallRecord) error {
	active := true
	runs, err := s.repo.Runs(ctx, RunFilter{AccountID: account.ID, ServerID: install.ServerID, Active: &active}, 1)
	if err != nil {
		return err
	}
	if len(runs) > 0 {
		return conflict("account_in_use", "Akun ini masih dipakai sesi yang berjalan di server itu")
	}
	defer s.lock(install.ServerID)()
	ctx, cancel := context.WithTimeout(ctx, checkTimeout)
	defer cancel()
	conn, err := s.servers.Dial(ctx, install.ServerID)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()
	found, err := lookAt(ctx, conn, conn.Platform)
	if err != nil {
		return failed("Logging out failed", install.ServerID, err)
	}
	if p, ok := found.programs[account.Provider]; ok {
		if _, made := found.folders[account.folder()]; made {
			if err := p.of(found.home, account).logout(ctx, conn); err != nil {
				return failed("Logging out failed", install.ServerID, err)
			}
		}
	}
	now := time.Now()
	install.Status, install.CheckedAt = LoggedOut, &now
	install.Email, install.Method, install.ExpiresAt, install.KeyLast4 = nil, nil, nil, nil
	install.InstalledAt, install.InstalledByID, install.InstalledByName = nil, nil, nil
	if err := s.repo.SaveInstall(ctx, install, "status", "checked_at", "email", "method", "expires_at", "key_last4", "installed_at", "installed_by_id", "installed_by_name"); err != nil {
		return err
	}
	s.record(ctx, "ai_account.logout", account, map[string]any{"server_id": install.ServerID, "server": install.ServerName})
	return nil
}

func (p program) logout(ctx context.Context, conn Runner) error {
	if p.provider == Codex {
		_, err := p.ask(ctx, conn, nil, request{Method: "account/logout"})
		return err
	}
	// It fails when only a key or token was there, so its files go first.
	if err := p.removeSecrets(ctx, conn); err != nil {
		return err
	}
	if _, err := output(ctx, conn, p.run("auth", "logout")); err != nil {
		st, after := p.status(ctx, conn, folder{})
		if after != nil || st.loggedIn {
			return errors.Join(err, after)
		}
	}
	return nil
}

func (p program) removeSecrets(ctx context.Context, conn Runner) error {
	if p.platform == server.PlatformWindows {
		return nil // neither is put on a PC
	}
	_, err := output(ctx, conn, server.ExecInput{Script: "rm -f " + server.Quote(p.dir+"/key") + " " + server.Quote(p.dir+"/token")})
	return err
}

// KeyResult is what happened on one server.
type KeyResult struct {
	Server core.Ref `json:"server"`
	OK     bool     `json:"ok"`
	Error  *string  `json:"error"`
}

// keyAccount returns an account whose keys the viewer may set.
func (s *Service) keyAccount(ctx context.Context, v Viewer, id uuid.UUID) (*AccountRecord, error) {
	account, err := s.repo.Account(ctx, id)
	if err != nil {
		return nil, err
	}
	if !v.Permissions.Has(permission.SettingsManage) || account.OwnerID != nil && *account.OwnerID != v.ID {
		return nil, errForbidden
	}
	if account.ProfileID != nil {
		return nil, errManaged
	}
	if account.Kind == KindBuiltin {
		return nil, errBuiltin
	}
	return account, nil
}

// each does something for an account on several servers and collects the results.
func (s *Service) each(ctx context.Context, account *AccountRecord, serverIDs []uuid.UUID, do func(i *InstallRecord) error) ([]*KeyResult, error) {
	results := make([]*KeyResult, len(serverIDs))
	var wg sync.WaitGroup
	for n, id := range serverIDs {
		name, err := s.servers.Name(ctx, id)
		if err != nil {
			return nil, err
		}
		results[n] = &KeyResult{Server: core.Ref{ID: id, Name: name}}
		wg.Go(func() {
			install, err := s.repo.Install(ctx, account.ID, id)
			if errors.Is(err, core.ErrNotFound) {
				err = errNotAllowed
			}
			if err == nil {
				err = do(install)
			}
			if err != nil {
				message := "Terjadi kesalahan di Jentera"
				var known *core.APIError
				if errors.As(err, &known) {
					message = known.Message
				} else {
					slog.Error("Changing an API key failed", "server_id", id, "account_id", account.ID, "error", err)
				}
				results[n].Error = &message
				return
			}
			results[n].OK = true
		})
	}
	wg.Wait()
	s.Changed(ctx, account.ID)
	return results, nil
}

// InstallKey hands an API key to the program on each server. Jentera keeps only its last
// four characters.
func (s *Service) InstallKey(ctx context.Context, v Viewer, id uuid.UUID, key string, serverIDs []uuid.UUID) ([]*KeyResult, error) {
	account, err := s.keyAccount(ctx, v, id)
	if err != nil {
		return nil, err
	}
	actor := core.Actor(ctx)
	return s.each(ctx, account, serverIDs, func(i *InstallRecord) error {
		if err := s.installKey(ctx, account, i, key); err != nil {
			return err
		}
		now, method, last4 := time.Now(), MethodAPIKey, key[len(key)-4:]
		i.Status, i.Method, i.KeyLast4, i.InstalledAt, i.InstalledByID, i.InstalledByName, i.CheckedAt = LoggedIn, &method, &last4, &now, &actor.ID, &actor.Name, &now
		i.Email, i.ExpiresAt = nil, nil
		if err := s.repo.SaveInstall(ctx, i, "status", "method", "key_last4", "installed_at", "installed_by_id", "installed_by_name", "checked_at", "email", "expires_at"); err != nil {
			return err
		}
		s.record(ctx, "ai_account.key_install", account, map[string]any{"server_id": i.ServerID, "server": i.ServerName, "key_last4": last4})
		return nil
	})
}

func (s *Service) installKey(ctx context.Context, account *AccountRecord, i *InstallRecord, key string) error {
	defer s.lock(i.ServerID)()
	ctx, cancel := context.WithTimeout(ctx, checkTimeout)
	defer cancel()
	conn, err := s.servers.Dial(ctx, i.ServerID)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()
	found, err := lookAt(ctx, conn, conn.Platform)
	if err != nil {
		return failed("Installing an API key failed", i.ServerID, err)
	}
	p, ok := found.programs[account.Provider]
	if !ok {
		return errMissing
	}
	p = p.of(found.home, account)
	if err := p.prepare(ctx, conn); err != nil {
		return failed("Installing an API key failed", i.ServerID, err)
	}
	if err := p.setKey(ctx, conn, key); err != nil {
		var known *core.APIError
		if errors.As(err, &known) {
			return err
		}
		return failed("Installing an API key failed", i.ServerID, err)
	}
	return nil
}

func (p program) setKey(ctx context.Context, conn Runner, key string) error {
	if p.provider == Codex { // which keeps it itself; the key goes over stdin
		if _, err := p.ask(ctx, conn, nil, request{"account/login/start", map[string]any{"type": "apiKey", "apiKey": key}}); err != nil {
			return errors.New(strings.ReplaceAll(err.Error(), key, "(key)"))
		}
		return nil
	}
	if p.platform == server.PlatformWindows {
		return conflict("server_not_supported", "API key Claude Code belum bisa dipasang lewat Jentera di PC Windows")
	}
	_, _ = output(ctx, conn, p.run("auth", "logout")) // one way of logging in per server
	file := p.dir + "/key"
	_, err := output(ctx, conn, server.ExecInput{Stdin: strings.NewReader(key),
		Script: "umask 077; cat > " + server.Quote(file+".new") + " && mv " + server.Quote(file+".new") + " " + server.Quote(file) + " && rm -f " + server.Quote(p.dir+"/token")})
	return err
}

// RemoveKey removes the API key from servers.
func (s *Service) RemoveKey(ctx context.Context, v Viewer, id uuid.UUID, serverIDs []uuid.UUID) ([]*KeyResult, error) {
	account, err := s.keyAccount(ctx, v, id)
	if err != nil {
		return nil, err
	}
	return s.each(ctx, account, serverIDs, func(i *InstallRecord) error {
		if i.Method != nil && *i.Method != MethodAPIKey {
			return conflict("not_a_key", "Akun ini login dengan cara lain di server itu. Pakai Logout")
		}
		return s.logout(ctx, account, i)
	})
}
