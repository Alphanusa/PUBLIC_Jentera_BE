package local

import (
	"bytes"
	"compress/gzip"
	"encoding/base64"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/alphanusa/public_jentera_be/core/server"
)

// installer makes the command that installs Jentera on a server from the user's computer.
// Servers cannot fetch their script from the Local workspace, so the command sends them
// one file that has everything in it.
type installer struct {
	dir     string
	windows bool
}

const remoteName = "jentera-pasang.sh"

func (i installer) command(row *server.Record, script string, programs map[string][]byte) (string, error) {
	content, err := bundle(script, programs)
	if err != nil {
		return "", err
	}
	file := filepath.Join(i.dir, row.ID.String()+".sh")
	if err := os.WriteFile(file, content, 0o600); err != nil {
		return "", err
	}
	host := row.Host
	copyHost := host
	if strings.Contains(host, ":") {
		copyHost = "[" + host + "]"
	}
	// The account of Jentera itself does not exist yet, so an administrator signs in.
	remote := fmt.Sprintf("'if [ $(id -u) = 0 ]; then bash %[1]s; else sudo bash %[1]s; fi; rm -f %[1]s'", remoteName)
	if i.windows { // PowerShell 5, which has no &&
		return fmt.Sprintf(`$a = Read-Host 'User admin di %s'; scp -P %d '%s' "${a}@%s:%s"; if ($?) { ssh -t -p %d "${a}@%s" %s }`,
			host, row.Port, strings.ReplaceAll(file, "'", "''"), copyHost, remoteName, row.Port, host, remote), nil
	}
	return fmt.Sprintf(`printf 'User admin di %s: '; read -r a; scp -P %d '%s' "${a}@%s:%s" && ssh -t -p %d "${a}@%s" %s`,
		host, row.Port, strings.ReplaceAll(file, "'", `'\''`), copyHost, remoteName, row.Port, host, remote), nil
}

// bundle returns a script that runs script with a curl that takes programs from the
// script itself. The checksums in script still decide whether they are right.
func bundle(script string, programs map[string][]byte) ([]byte, error) {
	var b bytes.Buffer
	b.WriteString(`#!/bin/bash
# Memasang Jentera di server ini. Dibuat oleh aplikasi desktop Jentera.
set -euo pipefail
main() {
export JENTERA_FILES
JENTERA_FILES="$(mktemp -d)"
trap 'rm -rf "$JENTERA_FILES"' EXIT
curl() { cp -- "$JENTERA_FILES/${2##*/}" "$4"; } # curl -fsSL ALAMAT -o FILE
export -f curl
`)
	files := maps.Clone(programs)
	files["install.sh"] = []byte(script)
	for _, name := range slices.Sorted(maps.Keys(files)) {
		var packed bytes.Buffer
		w := gzip.NewWriter(&packed)
		if _, err := w.Write(files[name]); err != nil {
			return nil, err
		}
		if err := w.Close(); err != nil {
			return nil, err
		}
		fmt.Fprintf(&b, "base64 -d <<'JENTERA_END' | gzip -d >\"$JENTERA_FILES/%s\"\n", name)
		encoded := base64.StdEncoding.EncodeToString(packed.Bytes())
		for line := range slices.Chunk([]byte(encoded), 76) {
			b.Write(line)
			b.WriteByte('\n')
		}
		b.WriteString("JENTERA_END\n")
	}
	b.WriteString(`bash "$JENTERA_FILES/install.sh"
}
main; exit
`)
	return b.Bytes(), nil
}
