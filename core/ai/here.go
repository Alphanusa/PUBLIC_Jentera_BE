package ai

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"

	"github.com/alphanusa/public_jentera_be/core/server"
)

// Here looks after the logins on the computer that this process runs on. The desktop app
// uses it for the profiles of that computer, which no server has to know of.
type Here struct {
	Run      Runner
	Platform string // server.PlatformLinux or server.PlatformWindows
}

var errNotHere = errors.New("program resminya belum terpasang di komputer ini")

// Place is where a program keeps a login: in the folder of a profile, or with "" where it
// does so by itself.
type Place struct{ Provider, Folder string }

// LoginState is what a program says about the login in a place.
type LoginState struct {
	Installed bool   // the program
	Status    string // LoggedIn, LoggedOut, CLIMissing, or Unknown
	Email     string
	Plan      string
	Method    string
}

func (h Here) find(ctx context.Context) (*survey, error) {
	found, err := lookAt(ctx, h.Run, h.Platform)
	if err != nil {
		return nil, fmt.Errorf("pencarian Codex dan Claude Code di komputer ini gagal (%w)", err)
	}
	return found, nil
}

// Look asks the programs who is logged in at each place.
func (h Here) Look(ctx context.Context, places []Place) (map[Place]LoginState, error) {
	found, err := h.find(ctx)
	if err != nil {
		return nil, err
	}
	states := make(map[Place]LoginState, len(places))
	var mu sync.Mutex
	var wg sync.WaitGroup
	for _, at := range places {
		wg.Go(func() {
			st := h.state(ctx, found, at)
			mu.Lock()
			defer mu.Unlock()
			states[at] = st
		})
	}
	wg.Wait()
	return states, nil
}

func (h Here) state(ctx context.Context, found *survey, at Place) LoginState {
	p, ok := found.programs[at.Provider]
	if !ok {
		return LoginState{Status: CLIMissing}
	}
	f, made := found.folders[at.Folder]
	if at.Folder == "" {
		made = found.own[at.Provider]
	}
	if !made { // asking would make it
		return LoginState{Installed: true, Status: LoggedOut}
	}
	st, err := p.at(found.home, at.Folder).status(ctx, h.Run, f)
	switch {
	case err != nil:
		slog.Warn("An AI program did not say who is logged in", "provider", at.Provider, "error", err)
		return LoginState{Installed: true, Status: Unknown}
	case !st.loggedIn:
		return LoginState{Installed: true, Status: LoggedOut}
	}
	state := LoginState{Installed: true, Status: LoggedIn, Method: st.method}
	if st.email != nil {
		state.Email = *st.email
	}
	if st.plan != nil {
		state.Plan = *st.plan
	}
	return state
}

func (h Here) program(ctx context.Context, at Place) (program, error) {
	if at.Folder == "" {
		return program{}, errors.New("login bawaan komputer ini tidak diubah oleh Jentera")
	}
	found, err := h.find(ctx)
	if err != nil {
		return program{}, err
	}
	p, ok := found.programs[at.Provider]
	if !ok {
		return program{}, errNotHere
	}
	return p.at(found.home, at.Folder), nil
}

// Login runs the login of a program in the folder of a profile, until the user finished it
// in the browser of this computer or ctx ends. It calls show with the link to open there.
// Claude Code opens a browser by itself; what its page gives when that did not work goes
// into code, with a line break.
func (h Here) Login(ctx context.Context, at Place, code <-chan string, show func(link string)) error {
	p, err := h.program(ctx, at)
	if err != nil {
		return err
	}
	if err := p.prepare(ctx, h.Run); err != nil {
		return fmt.Errorf("folder untuk login ini tidak bisa dibuat (%w)", err)
	}
	login := p.claudeLogin
	if p.provider == Codex {
		login = p.codexLogin("chatgpt")
	}
	problem, err := login(ctx, h.Run, "", code, func(link string, _ *string) { show(link) })
	switch {
	case ctx.Err() != nil:
		return ctx.Err()
	case problem != "":
		return errors.New(problem)
	case err != nil:
		return fmt.Errorf("programnya berhenti sebelum login selesai (%w)", err)
	}
	return nil
}

// Logout removes the login of a profile from this computer.
func (h Here) Logout(ctx context.Context, at Place) error {
	p, err := h.program(ctx, at)
	if errors.Is(err, errNotHere) {
		return nil // so there is nothing that could use it
	}
	if err != nil {
		return err
	}
	return p.logout(ctx, h.Run)
}

var _ Runner = (*server.Conn)(nil)
