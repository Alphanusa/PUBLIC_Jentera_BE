package mock

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// World is everything Jentera needs around it. Only Docker and Go are required.
type World struct {
	Root     string // the repository
	Provider *Provider
	Issuer   string
	SSHPort  string
	DBPort   string
	// API is the API's own address and PublicURL the one that browsers use.
	API, PublicURL string
	Env            []string // more settings of the API
	Race           bool     // look for data races; needs a C compiler

	name   string
	server *http.Server
	api    *exec.Cmd
}

const machineImage = "jentera-uji-server"

// Command runs a program and returns its output.
func Command(name string, args ...string) (string, error) {
	out, err := exec.Command(name, args...).CombinedOutput()
	if err != nil {
		return string(out), fmt.Errorf("%s %s: %w\n%s", name, strings.Join(args, " "), err, out)
	}
	return string(out), nil
}

// Start builds and starts everything but the API. Name tells its containers apart.
func (w *World) Start(name string) error {
	w.name = name
	provider, err := NewProvider(w.Issuer, w.PublicURL)
	if err != nil {
		return err
	}
	w.Provider = provider
	listener, err := net.Listen("tcp", strings.TrimPrefix(w.Issuer, "http://"))
	if err != nil {
		return err
	}
	w.server = &http.Server{Handler: provider, ReadHeaderTimeout: 5 * time.Second}
	go func() {
		if err := w.server.Serve(listener); !errors.Is(err, http.ErrServerClosed) {
			fmt.Println("mock provider:", err)
		}
	}()

	build := []string{"build", "-q", "-t", machineImage}
	if ca := os.Getenv("DOCKER_BUILD_CA"); ca != "" {
		build = append(build, "--network", "host", "--build-arg", "APT_PROXY="+os.Getenv("HTTPS_PROXY"), "--secret", "id=ca,src="+ca)
	}
	if _, err := Command("docker", append(build, filepath.Join(w.Root, "test/mock/machine"))...); err != nil {
		return err
	}
	// The host's network, so that "localhost" means the same thing everywhere.
	// AUDIT_CONTROL lets the kernel number the SSH logins, as on a real server.
	if _, err := Command("docker", "run", "-d", "--rm", "--name", w.machine(), "--network", "host", "--cap-add", "AUDIT_CONTROL", "-e", "SSH_PORT="+w.SSHPort, machineImage); err != nil {
		return err
	}
	if _, err := Command("docker", "run", "-d", "--rm", "--name", w.name+"-db", "--network", "host", "-e", "POSTGRES_HOST_AUTH_METHOD=trust", "-e", "POSTGRES_DB=jentera",
		"-e", "PGPORT="+w.DBPort, "postgres:17", "-c", "listen_addresses=127.0.0.1"); err != nil {
		return err
	}
	for range 100 {
		if _, err = Command("docker", "exec", w.name+"-db", "pg_isready", "-h", "127.0.0.1"); err == nil {
			break
		}
		time.Sleep(200 * time.Millisecond)
	}
	if err != nil {
		return err
	}
	if _, err := Command(filepath.Join(w.Root, "scripts/build-agent"), filepath.Join(w.dir(), "agent")); err != nil {
		return err
	}
	args := []string{"build", "-o", filepath.Join(w.dir(), "api")}
	if w.Race {
		args = append(args, "-race")
	}
	compile := exec.Command("go", append(args, "./cmd/api")...)
	compile.Dir = w.Root
	if out, err := compile.CombinedOutput(); err != nil {
		return fmt.Errorf("go build: %w\n%s", err, out)
	}
	return nil
}

func (w *World) dir() string     { return filepath.Join(os.TempDir(), w.name) }
func (w *World) machine() string { return w.name + "-server" }

// Machine runs script as root on the pretend server.
func (w *World) Machine(script string) (string, error) {
	return Command("docker", "exec", w.machine(), "bash", "-c", script)
}

// SQL changes the database behind the back of Jentera.
func (w *World) SQL(query string) (string, error) {
	return Command("docker", "exec", w.name+"-db", "psql", "-h", "127.0.0.1", "-p", w.DBPort, "-U", "postgres", "-d", "jentera", "-v", "ON_ERROR_STOP=1", "-c", query)
}

// StartAPI starts Jentera and waits until it answers.
func (w *World) StartAPI() error {
	host, port, err := net.SplitHostPort(strings.TrimPrefix(w.API, "http://"))
	if err != nil {
		return err
	}
	w.api = exec.Command(filepath.Join(w.dir(), "api"))
	w.api.Dir = w.dir()
	w.api.Env = append(os.Environ(), append([]string{
		"APP_ENV=development", "PUBLIC_URL=" + w.PublicURL, "SECRET_KEY=hanya-untuk-uji-hanya-untuk-uji-123",
		"OIDC_ISSUER=" + w.Issuer, "OIDC_CLIENT_ID=" + ClientID, "OIDC_CLIENT_SECRET=" + ClientSecret,
		"AGENT_DIR=" + filepath.Join(w.dir(), "agent"), "BIND_ADDRESS=" + host, "BIND_PORT=" + port, "METRICS_PORT=",
		"DB_HOST=127.0.0.1", "DB_PORT=" + w.DBPort, "DB_NAME=jentera", "DB_USER=postgres", "DB_PASSWORD=",
	}, w.Env...)...)
	w.api.Stdout, w.api.Stderr = os.Stdout, os.Stderr
	if err := w.api.Start(); err != nil {
		return err
	}
	for range 150 {
		res, err := http.Get(w.API + "/readyz")
		if err == nil {
			_ = res.Body.Close()
			if res.StatusCode == http.StatusOK {
				return nil
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	return errors.New("the API did not start")
}

// StopAPI ends Jentera as a deploy does, or at once when kill is set.
func (w *World) StopAPI(kill bool) error {
	if w.api == nil {
		return nil
	}
	api := w.api
	w.api = nil
	if kill {
		_ = api.Process.Kill()
		_ = api.Wait()
		return nil
	}
	_ = api.Process.Signal(os.Interrupt)
	return api.Wait()
}

// Stop removes everything that Start made.
func (w *World) Stop() {
	_ = w.StopAPI(false)
	if w.server != nil {
		_ = w.server.Shutdown(context.Background())
	}
	_, _ = Command("docker", "rm", "-f", w.machine(), w.name+"-db")
	_ = os.RemoveAll(w.dir())
}
