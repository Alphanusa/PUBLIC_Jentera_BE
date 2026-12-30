package local

import (
	"bytes"
	"crypto/rand"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/google/uuid"

	"github.com/alphanusa/public_jentera_be/core/server"
)

// The script gets its programs from the file, and its exit code comes through.
func TestBundle(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("the script runs on Linux servers")
	}
	program := make([]byte, 100_000)
	_, _ = rand.Read(program)
	out := filepath.Join(t.TempDir(), "hasil")
	content, err := bundle(`set -eu
URL=/agent/jentera-sudo
curl -fsSL "$URL-amd64" -o "$1"
! curl -fsSL "$URL-riscv" -o "$1.x" 2>/dev/null
exit 7
`, map[string][]byte{"jentera-sudo-amd64": program})
	if err != nil {
		t.Fatal(err)
	}
	content = bytes.Replace(content, []byte(`install.sh"`+"\n}"), []byte(`install.sh" '`+out+"'\n}"), 1)
	file := filepath.Join(t.TempDir(), "pasang.sh")
	if err := os.WriteFile(file, content, 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("bash", file)
	if text, _ := cmd.CombinedOutput(); cmd.ProcessState.ExitCode() != 7 {
		t.Errorf("exit code %d, want 7: %s", cmd.ProcessState.ExitCode(), text)
	}
	if got, err := os.ReadFile(out); err != nil || !bytes.Equal(got, program) {
		t.Errorf("the program came out as %d bytes, %v", len(got), err)
	}
}

func TestCommand(t *testing.T) {
	id := uuid.MustParse("01a2c85e-d493-740d-acf7-0e2301575d6d")
	const remote = `'if [ $(id -u) = 0 ]; then bash jentera-pasang.sh; else sudo bash jentera-pasang.sh; fi; rm -f jentera-pasang.sh'`
	dir := filepath.Join(t.TempDir(), "o'brien")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	file := string(filepath.Separator) + id.String() + ".sh"
	for _, tc := range []struct {
		windows bool
		host    string
		want    string
	}{
		{true, "web.contoh.id", `$a = Read-Host 'User admin di web.contoh.id'; scp -P 22 '` + filepath.Dir(dir) + `/o''brien` + file + `' "${a}@web.contoh.id:jentera-pasang.sh"; if ($?) { ssh -t -p 22 "${a}@web.contoh.id" ` + remote + ` }`},
		{false, "fd00::1", `printf 'User admin di fd00::1: '; read -r a; scp -P 22 '` + filepath.Dir(dir) + `/o'\''brien` + file + `' "${a}@[fd00::1]:jentera-pasang.sh" && ssh -t -p 22 "${a}@fd00::1" ` + remote},
	} {
		if runtime.GOOS == "windows" {
			t.Skip("the wanted paths are those of Linux")
		}
		got, err := installer{dir: dir, windows: tc.windows}.command(&server.Record{ID: id, Host: tc.host, Port: 22}, "exit 0", map[string][]byte{})
		if err != nil || got != tc.want {
			t.Errorf("command = %v\n got %s\nwant %s", err, got, tc.want)
		}
	}
}

func TestServerName(t *testing.T) {
	for name, want := range map[string]string{"laptop-dewi": "laptop-dewi", " .PC Déwi's": "PC Dwis", "笔记本": "Jentera Lokal", "a23456789012345678901234567890123456789012": "a234567890123456789012345678901234567890"} {
		if got := serverName(name); got != want {
			t.Errorf("serverName(%q) = %q, want %q", name, got, want)
		}
	}
}
