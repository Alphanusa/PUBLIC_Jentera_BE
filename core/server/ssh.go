package server

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"
)

const (
	dialTimeout    = 10 * time.Second
	keepaliveEvery = 15 * time.Second
	keepaliveWait  = 15 * time.Second
)

var (
	errHostKey  = errors.New("the server has another host key")
	errRejected = errors.New("the server refused the login")
	errScanned  = errors.New("host key read")
)

// hostKeyAlgorithms is the order in which a new server is asked for its host key. The
// install script prints the fingerprint of each.
var hostKeyAlgorithms = []string{
	ssh.KeyAlgoED25519, ssh.KeyAlgoECDSA256, ssh.KeyAlgoECDSA384, ssh.KeyAlgoECDSA521, ssh.KeyAlgoRSASHA512, ssh.KeyAlgoRSASHA256,
}

// dial signs in to a server. check decides on the host key; pinned, when not nil, is
// the only key type asked for, so a server with several keys shows the confirmed one.
func dial(ctx context.Context, host string, port int, username string, key ssh.Signer, pinned ssh.PublicKey, check func(ssh.PublicKey) error) (*ssh.Client, error) {
	config := &ssh.ClientConfig{
		User:              username,
		HostKeyAlgorithms: hostKeyAlgorithms,
		HostKeyCallback:   func(_ string, _ net.Addr, key ssh.PublicKey) error { return check(key) },
		ClientVersion:     "SSH-2.0-Jentera",
	}
	if key != nil {
		config.Auth = []ssh.AuthMethod{ssh.PublicKeys(key)}
	}
	if pinned != nil {
		config.HostKeyAlgorithms = []string{pinned.Type()}
		if pinned.Type() == ssh.KeyAlgoRSA {
			config.HostKeyAlgorithms = []string{ssh.KeyAlgoRSASHA512, ssh.KeyAlgoRSASHA256}
		}
	}
	ctx, cancel := context.WithTimeout(ctx, dialTimeout)
	defer cancel()
	address := net.JoinHostPort(host, strconv.Itoa(port))
	conn, err := (&net.Dialer{}).DialContext(ctx, "tcp", address)
	if err != nil {
		return nil, err
	}
	deadline, _ := ctx.Deadline()
	_ = conn.SetDeadline(deadline)
	c, channels, requests, err := ssh.NewClientConn(conn, address, config)
	if err != nil {
		_ = conn.Close()
		if strings.Contains(err.Error(), "unable to authenticate") {
			return nil, fmt.Errorf("%w: %w", errRejected, err)
		}
		// The pinned key type is gone: that is a changed host key too.
		var negotiation *ssh.AlgorithmNegotiationError
		if pinned != nil && errors.As(err, &negotiation) {
			return nil, fmt.Errorf("%w: %w", errHostKey, err)
		}
		return nil, err
	}
	_ = conn.SetDeadline(time.Time{})
	client := ssh.NewClient(c, channels, requests)
	go keepalive(client)
	return client, nil
}

// keepalive closes the client when the server stops answering, which a dead network
// path does not show by itself.
func keepalive(client *ssh.Client) {
	closed := make(chan struct{})
	go func() {
		_ = client.Wait()
		close(closed)
	}()
	ticker := time.NewTicker(keepaliveEvery)
	defer ticker.Stop()
	for {
		select {
		case <-closed:
			return
		case <-ticker.C:
		}
		answered := make(chan error, 1)
		go func() {
			_, _, err := client.SendRequest("keepalive@openssh.com", true, nil)
			answered <- err
		}()
		select {
		case <-closed:
			return
		case err := <-answered:
			if err != nil {
				_ = client.Close()
				return
			}
		case <-time.After(keepaliveWait):
			_ = client.Close()
			return
		}
	}
}

// Run executes script with sh as the user, with an environment that the user's shell
// files cannot change much, and returns its output. The user owns the account, so the
// output is information, not proof.
func Run(ctx context.Context, client *ssh.Client, script string, args ...string) (string, error) {
	session, err := client.NewSession()
	if err != nil {
		return "", err
	}
	defer func() { _ = session.Close() }()
	var out limited
	session.Stdout = &out
	command := `exec /usr/bin/env -i HOME="$HOME" USER="$USER" PATH="$HOME/.local/bin:$HOME/bin:/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin" LC_ALL=C /bin/sh -c ` + Quote(script) + " sh"
	for _, arg := range args {
		command += " " + Quote(arg)
	}
	done := make(chan error, 1)
	go func() { done <- session.Run(command) }()
	select {
	case err = <-done:
		return out.String(), err
	case <-ctx.Done():
		return "", ctx.Err()
	}
}

// limited keeps the first 256 KiB written to it.
type limited struct{ bytes.Buffer }

func (l *limited) Write(p []byte) (int, error) {
	if room := 256<<10 - l.Len(); room > 0 {
		l.Buffer.Write(p[:min(room, len(p))])
	}
	return len(p), nil
}

// Quote makes s one word for a POSIX shell.
func Quote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }
