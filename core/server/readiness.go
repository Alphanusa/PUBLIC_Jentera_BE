package server

import (
	"context"
	"encoding/base64"
	"slices"
	"strconv"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"
)

// Readiness is what a check found on a server.
type Readiness struct {
	CheckedAt time.Time   `json:"checked_at"`
	Home      string      `json:"home"`
	Tools     []Tool      `json:"tools"`
	Files     []FileCheck `json:"files"`
}

// Tool is a program Jentera or an agent uses; Path is nil when it is missing.
type Tool struct {
	Name string  `json:"name"`
	Path *string `json:"path"`
}

// FileCheck is a file that must belong to root and that the user cannot change.
type FileCheck struct {
	Path   string `json:"path"`
	OK     bool   `json:"ok"`
	Detail string `json:"detail"`
}

// checked is a Readiness with what else Jentera needs to know about the server.
type checked struct {
	Readiness
	version    string
	clock      time.Duration // the server's clock minus ours
	sudo       string
	heldReason string
}

// checkScript gets the folder of this Jentera and the files to check. It prints
// "kind<TAB>name<TAB>value" lines. A file in a folder that the
// user cannot open is reported as "hidden".
// shortcut: tools are searched in a fixed PATH, read the login shell's PATH when
// agents are installed through nvm or similar.
const checkScript = `
say() { printf '%s\t%s\t%s\n' "$1" "$2" "$3"; }
say home - "$HOME"
say clock - "$(date +%s)"
say version - "$(cat "$1/versi" 2>/dev/null)"
say server-id - "$(cat "$1/server-id" 2>/dev/null)"
say permit-key - "$(cat "$1/izin.pub" 2>/dev/null)"
shift
for name in codex claude tmux git; do say tool "$name" "$(command -v "$name")"; done
for path in /usr/lib/openssh/sftp-server /usr/libexec/openssh/sftp-server /usr/lib/ssh/sftp-server; do
  if [ -x "$path" ]; then say tool sftp "$path"; break; fi
done
for path in "$@"; do
  dir="${path%/*}"
  if [ ! -x "$dir" ]; then say file "$path" hidden
  elif [ ! -e "$path" ]; then say file "$path" missing
  elif [ -w "$path" ] || [ -w "$dir" ]; then say file "$path" "writable $(stat -c '%U:%G %a' "$path")"
  else say file "$path" "$(stat -c '%U:%G %a' "$path")"
  fi
done
`

const (
	fileLogin   = "/etc/ssh/jentera/authorized_keys"
	fileSSHD    = "/etc/ssh/sshd_config.d/00-jentera.conf"
	fileHelper  = "/usr/local/bin/jentera-sudo"
	fileSudoers = "/etc/sudoers.d/jentera"
)

func check(ctx context.Context, client *ssh.Client, jenteraID, serverID, permitKey string) (checked, error) {
	start := time.Now()
	// Only this folder belongs to one Jentera. Every other file is shared by all
	// Jenteras on the server.
	folder := "/etc/jentera/" + jenteraID
	filePermit := folder + "/izin.pub"
	out, err := Run(ctx, client, checkScript, folder, fileLogin, fileSSHD, fileHelper, fileSudoers, filePermit)
	if err != nil {
		return checked{}, err
	}
	return parseCheck(out, filePermit, serverID, permitKey, start), nil
}

func parseCheck(out, filePermit, serverID, permitKey string, now time.Time) checked {
	c := checked{sudo: "off", Readiness: Readiness{CheckedAt: now}}
	values, tools, files := map[string]string{}, map[string]string{}, map[string]string{}
	for line := range strings.Lines(out) {
		parts := strings.SplitN(strings.TrimSuffix(line, "\n"), "\t", 3)
		if len(parts) != 3 {
			continue
		}
		switch parts[0] {
		case "tool":
			tools[parts[1]] = parts[2]
		case "file":
			files[parts[1]] = parts[2]
		default:
			values[parts[0]] = parts[2]
		}
	}
	c.Home, c.version = values["home"], values["version"]
	if clock, err := strconv.ParseInt(values["clock"], 10, 64); err == nil {
		c.clock = time.Unix(clock, 0).Sub(now).Round(time.Second)
	}
	for _, name := range []string{"codex", "claude", "tmux", "git", "sftp"} {
		tool := Tool{Name: name}
		if path := tools[name]; path != "" {
			tool.Path = &path
		}
		c.Tools = append(c.Tools, tool)
	}

	// Another Jentera may use sudo here while this one does not, so the key tells.
	installed := files[filePermit] != "missing" && files[filePermit] != ""
	paths := []string{fileLogin, fileSSHD}
	if installed {
		paths = append(paths, fileHelper, fileSudoers, filePermit)
	}
	for _, path := range paths {
		file := FileCheck{Path: path, Detail: files[path]}
		file.OK, file.Detail = judge(files[path])
		c.Files = append(c.Files, file)
	}
	if !installed {
		return c
	}
	c.sudo = "active"
	bad := slices.IndexFunc(c.Files, func(f FileCheck) bool { return !f.OK })
	switch {
	case bad >= 0:
		c.heldReason = c.Files[bad].Path + " tidak aman: " + c.Files[bad].Detail
	case values["permit-key"] != permitKey || values["server-id"] != serverID:
		c.heldReason = "Kunci pemeriksa izin di server bukan milik pendaftaran ini"
	}
	if c.heldReason != "" {
		c.sudo = "held"
	}
	return c
}

// judge turns the script's words for one file into a result.
func judge(found string) (ok bool, detail string) {
	switch found {
	case "hidden":
		return true, "folder hanya bisa dibuka root"
	case "missing", "":
		return false, "tidak ada"
	}
	found, writable := strings.CutPrefix(found, "writable ")
	if writable {
		return false, found + ", bisa diubah user ini"
	}
	owner, mode, _ := strings.Cut(found, " ")
	bits, err := strconv.ParseUint(mode, 8, 32)
	return err == nil && strings.HasPrefix(owner, "root:") && bits&0o022 == 0, found
}

func encodePermitKey(public []byte) string { return base64.StdEncoding.EncodeToString(public) }
