package repository

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"
	"github.com/google/uuid"

	"github.com/alphanusa/public_jentera_be/core"
	"github.com/alphanusa/public_jentera_be/core/audit"
	"github.com/alphanusa/public_jentera_be/core/connection"
	"github.com/alphanusa/public_jentera_be/core/emergency"
	"github.com/alphanusa/public_jentera_be/core/git"
	"github.com/alphanusa/public_jentera_be/core/permission"
	"github.com/alphanusa/public_jentera_be/core/server"
	"github.com/alphanusa/public_jentera_be/internal/common/pgtest"
	auditrepo "github.com/alphanusa/public_jentera_be/internal/modules/audit/repository"
	connectionrepo "github.com/alphanusa/public_jentera_be/internal/modules/connection/repository"
	emergencyrepo "github.com/alphanusa/public_jentera_be/internal/modules/emergency/repository"
)

// gitHub answers the requests of a GitHub App as GitHub does.
type gitHub struct {
	*httptest.Server
	t   *testing.T
	key *rsa.PrivateKey

	mu        sync.Mutex
	installed bool
	repos     []string
	minted    []string // the repos of the tokens, in order
	revoked   []string
	gone      bool
}

const appID = 4711

func newGitHub(t *testing.T) *gitHub {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	g := &gitHub{t: t, key: key}
	app := func(next func(w http.ResponseWriter, r *http.Request)) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			g.mu.Lock()
			defer g.mu.Unlock()
			proof, err := jwt.ParseSigned(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "), []jose.SignatureAlgorithm{jose.RS256})
			claims := jwt.Claims{}
			if err == nil {
				err = proof.Claims(&key.PublicKey, &claims)
			}
			if err == nil {
				err = claims.Validate(jwt.Expected{Issuer: fmt.Sprint(appID)})
			}
			if err != nil || g.gone || claims.Expiry.Time().Sub(claims.IssuedAt.Time()) > 10*time.Minute {
				http.Error(w, `{"message":"A JSON web token could not be decoded"}`, http.StatusUnauthorized)
				return
			}
			next(w, r)
		}
	}
	answer := func(w http.ResponseWriter, status int, v any) {
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(v)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /app-manifests/{code}/conversions", func(w http.ResponseWriter, r *http.Request) {
		if r.PathValue("code") != "kode" {
			answer(w, 404, map[string]string{"message": "Not Found"})
			return
		}
		answer(w, 201, map[string]any{"id": appID, "slug": "jentera-acme", "name": "Jentera acme", "owner": map[string]string{"login": "Acme", "type": "Organization"},
			"pem": string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}))})
	})
	mux.HandleFunc("GET /app/installations", app(func(w http.ResponseWriter, _ *http.Request) {
		list := []any{}
		if g.installed {
			list = append(list, map[string]any{"id": 9, "account": map[string]string{"login": "Acme"}, "repository_selection": "selected", "suspended_at": nil})
		}
		answer(w, 200, list)
	}))
	mux.HandleFunc("POST /app/installations/9/access_tokens", app(func(w http.ResponseWriter, r *http.Request) {
		var want struct {
			Repositories []string
			Permissions  map[string]string
		}
		_ = json.NewDecoder(r.Body).Decode(&want)
		for _, name := range want.Repositories {
			if !slices.Contains(g.repos, "Acme/"+name) {
				answer(w, 422, map[string]string{"message": "There is at least one repository that does not exist or is not accessible"})
				return
			}
			g.minted = append(g.minted, name)
		}
		answer(w, 201, map[string]any{"token": fmt.Sprintf("ghs_%s%d", strings.Join(want.Repositories, ""), len(g.minted)), "expires_at": time.Now().Add(time.Hour)})
	}))
	mux.HandleFunc("GET /installation/repositories", func(w http.ResponseWriter, r *http.Request) {
		g.mu.Lock()
		defer g.mu.Unlock()
		var page int
		_, _ = fmt.Sscan(r.URL.Query().Get("page"), &page)
		list := []any{}
		for _, name := range g.repos[min((page-1)*100, len(g.repos)):min(page*100, len(g.repos))] {
			list = append(list, map[string]any{"full_name": name, "private": true})
		}
		answer(w, 200, map[string]any{"total_count": len(g.repos), "repositories": list})
	})
	mux.HandleFunc("DELETE /app/installations/9", app(func(w http.ResponseWriter, _ *http.Request) {
		g.installed = false
		w.WriteHeader(204)
	}))
	mux.HandleFunc("DELETE /installation/token", func(w http.ResponseWriter, r *http.Request) {
		g.mu.Lock()
		defer g.mu.Unlock()
		g.revoked = append(g.revoked, strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))
		w.WriteHeader(204)
	})
	g.Server = httptest.NewServer(mux)
	t.Cleanup(g.Close)
	return g
}

func (g *gitHub) set(f func()) {
	g.mu.Lock()
	defer g.mu.Unlock()
	f()
}

func (g *gitHub) seen(list *[]string) []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(*list)
}

type owners struct{}

func (owners) Permissions(context.Context, uuid.UUID) (permission.Set, error) {
	return permission.All, nil
}

type fixture struct {
	*testing.T
	hub         *gitHub
	git         *git.Service
	connections *connection.Service
	emergency   *emergency.Service
	user        core.Ref
	viewer      connection.Viewer
	ctx         context.Context
	askers      map[string]*git.Asker
	home        string
	jentera     uuid.UUID
}

func setup(t *testing.T) *fixture {
	db := pgtest.Pool(t)
	f := &fixture{T: t, hub: newGitHub(t), user: core.Ref{ID: core.NewID(), Name: "Dana"}, askers: map[string]*git.Asker{}, home: t.TempDir(), jentera: uuid.New()}
	t.Cleanup(func() {
		for _, of := range []string{"git.apps WHERE owner_id", "connection.connections WHERE owner_id", "audit.logs WHERE actor_id", "audit.activities WHERE actor_id"} {
			if err := db.Exec("DELETE FROM "+of+" = ?", f.user.ID).Error; err != nil {
				t.Error(err)
			}
		}
	})
	f.viewer, f.ctx = connection.Viewer{ID: f.user.ID}, core.WithActor(context.Background(), f.user)
	events, log := core.NewEvents(), audit.New(auditrepo.New(db))
	f.connections = connection.New(connectionrepo.New(db), owners{}, func(context.Context, uuid.UUID) (string, error) { return "", core.ErrNotFound }, log, events)
	f.emergency = emergency.New(emergencyrepo.New(db), log, events)
	vault, err := core.NewVault(strings.Repeat("ab", 32))
	f.must(err)
	f.git = git.New(git.Deps{Repo: New(db), Vault: vault, Connections: f.connections, Owners: owners{}, Emergency: f.emergency, Audit: log, Events: events,
		URL: "https://jentera.test", API: f.hub.URL, Web: "https://github.test",
		Asker: func(_ context.Context, _ uuid.UUID, session string) (*git.Asker, error) {
			if asker := f.askers[session]; asker != nil {
				return asker, nil
			}
			return nil, core.ErrNotFound
		}})
	f.emergency.OnStop(f.git)
	f.connections.OnRevoked(f.git.ConnectionEnded)
	f.askers["orang"] = &git.Asker{OwnerID: f.user.ID, Session: core.Ref{ID: core.NewID(), Name: "Terminal"}}

	f.must(os.Mkdir(filepath.Join(f.home, ".jentera"), 0o700))
	listener, err := net.Listen("unix", filepath.Join(f.home, ".jentera", f.jentera.String()+".git.sock"))
	f.must(err)
	serving := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.git.Serve(w, r, core.Ref{ID: core.NewID(), Name: "dev"})
	})}
	go func() { _ = serving.Serve(listener) }()
	t.Cleanup(func() { _ = serving.Close() })
	return f
}

func (f *fixture) must(err error) {
	f.Helper()
	if err != nil {
		f.Fatal(err)
	}
}

// connect makes the app and installs it, as a person does on the pages of GitHub.
func (f *fixture) connect(repos ...string) *git.App {
	f.Helper()
	form, err := f.git.Begin(f.ctx, "acme", "")
	f.must(err)
	_, state, _ := strings.Cut(form.URL, "?state=")
	app, err := f.git.Finish(f.ctx, state, "kode")
	f.must(err)
	f.hub.set(func() { f.hub.installed, f.hub.repos = true, repos })
	app, err = f.git.Check(f.ctx, f.viewer, app.ID)
	f.must(err)
	return app
}

// command runs git as a program in a terminal of Jentera does.
func (f *fixture) command(session, stdin string, args ...string) *exec.Cmd {
	name, value := server.GitEnv()
	cmd := exec.Command("git", args...)
	cmd.Dir, cmd.Stdin = f.home, strings.NewReader(stdin)
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + f.home, "GIT_TERMINAL_PROMPT=0", "http_proxy=http://127.0.0.1:1",
		"JENTERA_ID=" + f.jentera.String(), "JENTERA_SESSION=" + session, name + "=" + value}
	return cmd
}

func question(repo string) string { return "protocol=https\nhost=github.com\npath=" + repo + "\n\n" }

// fill asks git for the login of a repo and returns its password and what the person reads.
func (f *fixture) fill(session, repo string) (password, said string) {
	f.Helper()
	var errors strings.Builder
	cmd := f.command(session, question(repo), "credential", "fill")
	cmd.Stderr = &errors
	out, _ := cmd.Output() // without a login git fails
	for line := range strings.Lines(string(out)) {
		if value, ok := strings.CutPrefix(line, "password="); ok {
			password = strings.TrimSpace(value)
		}
	}
	return password, errors.String()
}

func (f *fixture) chat(access connection.Access) (*connection.Record, string) {
	f.Helper()
	row, err := f.connections.Approve(f.ctx, "client", connection.App{Name: "Claude"}, nil, "", access)
	f.must(err)
	g, err := f.connections.Grant(f.ctx, row.ID)
	f.must(err)
	chat, err := f.connections.Register(f.ctx, g, connection.Registration{Label: "Perbaiki login"})
	f.must(err)
	session := core.Ref{ID: core.NewID(), Name: "Agent"}
	f.askers[session.ID.String()] = &git.Asker{OwnerID: core.NewID(), Via: core.Via{Connection: g.Ref(), Chat: &core.Ref{ID: chat.ID, Name: chat.Label}}, Session: session, AI: true}
	return row, session.ID.String()
}

// answer waits for the question to the user and answers it.
func (f *fixture) answer(approve bool) *connection.AccessRequest {
	f.Helper()
	for range 200 {
		list, err := f.connections.AccessRequests(f.ctx, f.viewer)
		f.must(err)
		if len(list) > 0 {
			_, err := f.connections.Decide(f.ctx, f.viewer, list[0].ID, approve, false)
			f.must(err)
			return list[0]
		}
		time.Sleep(50 * time.Millisecond)
	}
	f.Fatal("nobody asked")
	return nil
}

func TestConnect(t *testing.T) {
	f := setup(t)
	form, err := f.git.Begin(f.ctx, " acme ", "")
	f.must(err)
	to, state, _ := strings.Cut(form.URL, "?state=")
	m := form.Manifest
	if to != "https://github.test/organizations/acme/settings/apps/new" || m.RedirectURL != "https://jentera.test/koneksi/github" || m.SetupURL != m.RedirectURL || m.Public ||
		len(m.Name) > 34 || m.Permissions["contents"] != "write" || m.Permissions["administration"] != "" {
		t.Errorf("form %+v", form)
	}
	if _, err := f.git.Finish(core.WithActor(context.Background(), core.Ref{ID: core.NewID(), Name: "Lain"}), state, "kode"); core.ErrorCode(err) != "git_expired" {
		t.Errorf("somebody else ended it: %v", err)
	}
	app, err := f.git.Finish(f.ctx, state, "kode")
	f.must(err)
	if app.Status != git.StatusNotInstalled || app.Account != "Acme" || app.InstallURL != "https://github.test/apps/jentera-acme/installations/new" ||
		app.SettingsURL != "https://github.test/organizations/Acme/settings/apps/jentera-acme" {
		t.Errorf("app %+v", app)
	}
	if _, err := f.git.Finish(f.ctx, state, "kode"); core.ErrorCode(err) != "git_expired" {
		t.Errorf("it worked twice: %v", err)
	}
	var repos []string
	for i := range 150 {
		repos = append(repos, fmt.Sprintf("Acme/repo%03d", i))
	}
	f.hub.set(func() { f.hub.installed, f.hub.repos = true, repos })
	app, err = f.git.Check(f.ctx, f.viewer, app.ID)
	f.must(err)
	if app.Status != git.StatusReady || len(app.Repos) != 150 || app.AllRepos {
		t.Errorf("app with %d repos: %+v", len(app.Repos), app.Status)
	}
	if list, err := f.git.List(f.ctx, connection.Viewer{ID: core.NewID()}); err != nil || len(list) != 0 {
		t.Errorf("somebody else sees %v, %v", list, err)
	}

	f.hub.set(func() { f.hub.gone = true })
	app, err = f.git.Check(f.ctx, f.viewer, app.ID)
	if err != nil || app.Status != git.StatusFailed || app.Problem == nil {
		t.Errorf("deleted at GitHub: %+v, %v", app, err)
	}
	f.hub.set(func() { f.hub.gone = false })
	_, err = f.git.Check(f.ctx, f.viewer, app.ID)
	f.must(err)
	f.must(f.git.Delete(f.ctx, f.viewer, app.ID))
	if f.hub.installed {
		t.Error("the app stayed installed")
	}
	if list, err := f.git.List(f.ctx, f.viewer); err != nil || len(list) != 0 {
		t.Errorf("after deleting: %v, %v", list, err)
	}

	for _, bad := range []string{"a/b", "acme?x=1", strings.Repeat("a", 40)} {
		if _, err := f.git.Begin(f.ctx, bad, ""); core.ErrorCode(err) != "bad_organization" {
			t.Errorf("%q: %v", bad, err)
		}
	}
}

// TestLocal begins in the Local workspace, which only the computer itself reaches.
func TestLocal(t *testing.T) {
	s := git.New(git.Deps{})
	form, err := s.Begin(context.Background(), "", "http://127.0.0.1:4321")
	if err != nil || !strings.HasPrefix(form.URL, "https://github.com/settings/apps/new?state=") || form.Manifest.RedirectURL != "http://127.0.0.1:4321/koneksi/github" || form.Manifest.SetupURL != "" {
		t.Errorf("form %+v, %v", form, err)
	}
	for _, bad := range []string{"", "http://evil.test", "https://127.0.0.1", "http://127.0.0.1:1/x", "http://u@127.0.0.1"} {
		if _, err := s.Begin(context.Background(), "", bad); core.ErrorCode(err) != "bad_address" {
			t.Errorf("%q: %v", bad, err)
		}
	}
}

// TestPerson runs git itself in a terminal that a person opened.
func TestPerson(t *testing.T) {
	f := setup(t)
	if password, said := f.fill("orang", "Acme/web.git"); password != "" || !strings.Contains(said, "GitHub belum dihubungkan") {
		t.Errorf("before connecting: %q, %q", password, said)
	}
	f.connect("Acme/web")
	password, said := f.fill("orang", "acme/Web.git/info/lfs")
	if password != "ghs_web1" || said != "" {
		t.Errorf("got %q, %q", password, said)
	}
	if again, _ := f.fill("orang", "Acme/web.git"); again != password {
		t.Errorf("a second token %q", again)
	}
	if got, said := f.fill("lain", "Acme/web.git"); got != "" {
		t.Errorf("a session that is not there got %q, %q", got, said)
	}

	// Programs that are not git.
	out, err := f.command("orang", "", "github-token", "Acme/web").Output()
	if err != nil || string(out) != password+"\n" {
		t.Errorf("git github-token: %q, %v", out, err)
	}
	for _, args := range [][]string{{"init", "-q"}, {"remote", "add", "origin", "git@github.com:Acme/web.git"}} {
		f.must(f.command("orang", "", args...).Run())
	}
	if out, err := f.command("orang", "", "github-token").Output(); err != nil || string(out) != password+"\n" {
		t.Errorf("git github-token in a clone: %q, %v", out, err)
	}

	// A token that did not work is not given again.
	f.must(f.command("orang", question("Acme/web.git")[:len(question("Acme/web.git"))-1]+"username=x-access-token\npassword="+password+"\n\n", "credential", "reject").Run())
	if again, _ := f.fill("orang", "Acme/web.git"); again != "ghs_web2" {
		t.Errorf("after a refusal: %q", again)
	}

	// Without Jentera the own login of the person works, and git keeps it where it did.
	f.must(os.WriteFile(filepath.Join(f.home, ".gitconfig"), []byte("[credential]\n\thelper = store\n"), 0o600))
	own := "protocol=https\nhost=github.com\nusername=dana\npassword=rahasia\n\n"
	f.must(f.command("orang", own, "credential", "approve").Run())
	if stored, err := os.ReadFile(filepath.Join(f.home, ".git-credentials")); err != nil || string(stored) != "https://dana:rahasia@github.com\n" {
		t.Errorf("stored %q, %v", stored, err)
	}
	if got, said := f.fill("orang", "lain/repo.git"); got != "rahasia" || said != "" {
		t.Errorf("the own login: %q, %q", got, said)
	}
	if got, _ := f.fill("orang", "Acme/web.git"); got != "ghs_web2" {
		t.Errorf("Jentera does not come first: %q", got)
	}
	f.must(f.command("orang", own, "credential", "reject").Run())
	if got, said := f.fill("orang", "Acme/lain.git"); got != "" || !strings.Contains(said, "belum dibuka untuk Jentera. User bisa memilihnya di https://github.test/apps/jentera-acme/installations/new") {
		t.Errorf("a repo that is not open: %q, %q", got, said)
	}
}

// TestAgent runs git in the terminal of an AI, whose owner has to open each repo.
func TestAgent(t *testing.T) {
	f := setup(t)
	f.connect("Acme/web", "Acme/api", "Acme/gaji")
	row, session := f.chat(connection.Access{Repos: []string{"acme/API"}})
	if got, said := f.fill(session, "Acme/api.git"); got != "ghs_api1" || said != "" {
		t.Errorf("a repo of the connection: %q, %q", got, said)
	}

	var asked *connection.AccessRequest
	var wg sync.WaitGroup
	wg.Go(func() { asked = f.answer(true) })
	got, said := f.fill(session, "Acme/web.git")
	wg.Wait()
	if got != "ghs_web2" || !strings.Contains(said, "Jentera: menunggu izin user untuk repo Acme/web di https://jentera.test/izin") {
		t.Errorf("an allowed repo: %q, %q", got, said)
	}
	if asked.Kind != connection.KindRepo || *asked.Repo != "Acme/web" || asked.Reason != "git di sesi Agent, server dev" || asked.Chat.Name != "Perbaiki login" {
		t.Errorf("asked %+v", asked)
	}
	if c, err := f.connections.Get(f.ctx, f.viewer, row.ID); err != nil || !slices.Equal(c.Access.Repos, []string{"acme/API", "Acme/web"}) {
		t.Errorf("the connection has %v, %v", c.Access.Repos, err)
	}

	wg.Go(func() { f.answer(false) })
	if got, said := f.fill(session, "Acme/gaji.git"); got != "" || !strings.Contains(said, "user tidak mengizinkan repo Acme/gaji") {
		t.Errorf("a refused repo: %q, %q", got, said)
	}
	wg.Wait()

	_, err := f.emergency.Stop(f.ctx, "")
	f.must(err)
	t.Cleanup(func() { _, _ = f.emergency.Resume(f.ctx, "") })
	if revoked := f.hub.seen(&f.hub.revoked); len(revoked) != 2 {
		t.Errorf("the stop ended %v", revoked)
	}
	if got, said := f.fill(session, "Acme/web.git"); got != "" || !strings.Contains(said, "stop darurat") {
		t.Errorf("while stopped: %q, %q", got, said)
	}
	if got, _ := f.fill("orang", "Acme/web.git"); got == "" {
		t.Error("a person cannot work while AI is stopped")
	}
	_, err = f.emergency.Resume(f.ctx, "")
	f.must(err)
	if got, _ := f.fill(session, "Acme/web.git"); got == "" {
		t.Error("nothing after the stop")
	}
	_, err = f.connections.Revoke(f.ctx, f.viewer, row.ID)
	f.must(err)
	if revoked := f.hub.seen(&f.hub.revoked); len(revoked) != 3 {
		t.Errorf("the end of the connection ended %v", revoked)
	}
	if got, said := f.fill(session, "Acme/web.git"); got != "" || !strings.Contains(said, "sudah diputus") {
		t.Errorf("after the connection: %q, %q", got, said)
	}
}
