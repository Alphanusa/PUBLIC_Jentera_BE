package server

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// heavyHome is a home folder in which the limit is set as on a server.
type heavyHome struct {
	*testing.T
	dir string
}

func (h heavyHome) sh(script string, env ...string) *exec.Cmd {
	cmd := exec.Command("sh", "-c", script)
	cmd.Dir, cmd.Env = h.dir, append(os.Environ(), append([]string{"HOME=" + h.dir, "JENTERA_ID=uji", "JENTERA_HEAVY="}, env...)...)
	return cmd
}

func (h heavyHome) limit(n int) {
	h.Helper()
	cmd := h.sh(heavySetup, "JENTERA_LIMIT="+strconv.Itoa(n))
	cmd.Stdin = strings.NewReader(heavy)
	if out, err := cmd.CombinedOutput(); err != nil {
		h.Fatalf("limit %d: %v %s", n, err, out)
	}
}

// begin starts a heavy command that runs until the file name.end exists, and is in
// name.begun when it has begun.
func (h heavyHome) begin(name string) *exec.Cmd {
	h.Helper()
	cmd := h.sh("exec ~/.jentera/heavy sh -c ': > " + name + ".begun; while [ ! -e " + name + ".end ]; do sleep 0.05; done'")
	if err := cmd.Start(); err != nil {
		h.Fatal(err)
	}
	h.Cleanup(func() { h.end(name); _ = cmd.Wait() })
	return cmd
}

func (h heavyHome) end(name string) {
	if err := os.WriteFile(filepath.Join(h.dir, name+".end"), nil, 0o600); err != nil {
		h.Error(err)
	}
}

func (h heavyHome) begins(name string, within time.Duration) bool {
	for end := time.Now().Add(within); ; time.Sleep(20 * time.Millisecond) {
		if _, err := os.Stat(filepath.Join(h.dir, name+".begun")); err == nil {
			return true
		}
		if time.Now().After(end) {
			return false
		}
	}
}

const soon, notNow = 5 * time.Second, 1500 * time.Millisecond

func TestHeavyWaitsForItsTurn(t *testing.T) {
	t.Parallel()
	h := heavyHome{t, t.TempDir()}
	h.limit(2)
	h.begin("a")
	h.begin("b")
	if !h.begins("a", soon) || !h.begins("b", soon) {
		t.Fatal("two commands do not run at once")
	}
	h.begin("c")
	if h.begins("c", notNow) {
		t.Fatal("a third command did not wait")
	}
	h.begin("d") // after c in the line
	h.end("a")
	if !h.begins("c", soon) {
		t.Fatal("the first in line did not get the free turn")
	}
	if h.begins("d", notNow) {
		t.Fatal("two commands got one turn")
	}
	h.limit(3) // also for who waits already
	if !h.begins("d", soon) {
		t.Fatal("the higher limit does not count")
	}
	h.begin("e")
	if h.begins("e", notNow) {
		t.Fatal("a fourth command did not wait")
	}
	h.limit(0)
	if !h.begins("e", soon) {
		t.Fatal("it still waits without a limit")
	}
}

func TestHeavyGivesItsTurnBack(t *testing.T) {
	t.Parallel()
	h := heavyHome{t, t.TempDir()}
	h.limit(1)
	killed := h.begin("a")
	if !h.begins("a", soon) {
		t.Fatal("it does not run")
	}
	_ = killed.Process.Kill()
	// What stays in the background keeps no turn, and a heavy command may use heavy itself.
	out, err := h.sh(`~/.jentera/heavy sh -c 'sleep 20 >/dev/null 2>&1 & ~/.jentera/heavy echo "$1"; exit 7' sh 'dua  kata'`).Output()
	if code := exitCode(err); code != 7 || string(out) != "dua  kata\n" {
		t.Errorf("exit code %d, output %q", code, out)
	}
	done := make(chan error, 1)
	go func() { done <- h.sh("~/.jentera/heavy true").Run() }()
	select {
	case err := <-done:
		if err != nil {
			t.Error(err)
		}
	case <-time.After(soon):
		t.Error("a program in the background keeps the turn")
	}
}

func TestHeavyWithoutFlock(t *testing.T) {
	t.Parallel()
	h := heavyHome{t, t.TempDir()}
	broken := t.TempDir()
	if err := os.WriteFile(filepath.Join(broken, "flock"), []byte("#!/bin/sh\nexit 127\n"), 0o700); err != nil { //nolint:gosec // It has to run.
		t.Fatal(err)
	}
	cmd := h.sh(heavySetup, "JENTERA_LIMIT=1", "PATH="+broken+":"+os.Getenv("PATH"))
	cmd.Stdin = strings.NewReader(heavy)
	if code := exitCode(cmd.Run()); code != exitNoFlock {
		t.Errorf("exit code %d", code)
	}
	if left, _ := filepath.Glob(h.dir + "/.jentera/heavy.[0-9]*"); len(left) > 0 {
		t.Errorf("left behind: %v", left)
	}
}

func exitCode(err error) int {
	if err == nil {
		return 0
	}
	if exit, ok := err.(*exec.ExitError); ok { //nolint:errorlint // Run and Output do not wrap it.
		return exit.ExitCode()
	}
	return -1
}
