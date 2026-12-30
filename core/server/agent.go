package server

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io/fs"
	"strings"
)

// AgentFiles is the Jentera Agent release that this Jentera installs, read from
// AGENT_DIR (see scripts/build-agent) or built into the desktop app.
type AgentFiles struct {
	Version  string
	script   string
	programs map[string][]byte
	sums     map[string]string
}

// LoadAgentFiles reads the release from dir.
func LoadAgentFiles(dir fs.FS) (*AgentFiles, error) {
	a := &AgentFiles{programs: map[string][]byte{}, sums: map[string]string{}}
	read := func(name string) ([]byte, error) {
		data, err := fs.ReadFile(dir, name)
		if err != nil {
			return nil, fmt.Errorf("the Jentera Agent release: %w; make it with: make agent", err)
		}
		return data, nil
	}
	version, err := read("versi")
	if err != nil {
		return nil, err
	}
	script, err := read("install.sh")
	if err != nil {
		return nil, err
	}
	a.Version, a.script = strings.TrimSpace(string(version)), string(script)
	for _, name := range []string{"jentera-sudo-amd64", "jentera-sudo-arm64"} {
		data, err := read(name)
		if err != nil {
			return nil, err
		}
		sum := sha256.Sum256(data)
		a.programs[name], a.sums[name] = data, hex.EncodeToString(sum[:])
	}
	return a, nil
}

// Programs returns the files that the install script downloads, by name.
func (a *AgentFiles) Programs() map[string][]byte { return a.programs }

// Program returns one of the files that the install script downloads.
func (a *AgentFiles) Program(name string) ([]byte, bool) {
	data, ok := a.programs[name]
	return data, ok
}

// Script fills in install.sh for one server. Every value goes inside single quotes
// there, so none may contain one.
func (a *AgentFiles) Script(publicURL, jenteraID, jenteraName, user, loginKey, permitKey, serverID string) (string, error) {
	values := map[string]string{
		"JENTERA_ID": jenteraID, "JENTERA_NAME": jenteraName,
		"USER": user, "LOGIN_KEY": loginKey, "PERMIT_KEY": permitKey, "SERVER_ID": serverID, "VERSION": a.Version,
		"DOWNLOAD_URL": publicURL + "/agent/jentera-sudo", "SHA256_AMD64": a.sums["jentera-sudo-amd64"], "SHA256_ARM64": a.sums["jentera-sudo-arm64"],
	}
	script := a.script
	for name, value := range values {
		if strings.ContainsAny(value, "'\n") {
			return "", fmt.Errorf("%s cannot be put in the install script", name)
		}
		placeholder := "'@@" + name + "@@'"
		if !strings.Contains(script, placeholder) {
			return "", fmt.Errorf("install.sh has no %s", placeholder)
		}
		script = strings.ReplaceAll(script, placeholder, "'"+value+"'")
	}
	return script, nil
}
