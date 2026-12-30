package server

import (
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
	address := net.JoinHostPort(host, strconv.Itoa(port))
	dialing, cancel := context.WithTimeout(ctx, dialTimeout)
	defer cancel()
	conn, err := (&net.Dialer{}).DialContext(dialing, "tcp", address)
	if err != nil {
		return nil, err
	}
	return handshake(dialing, conn, address, username, key, pinned, check)
}

// handshake is dial on an open connection, which it closes when it fails.
func handshake(ctx context.Context, conn net.Conn, address, username string, key ssh.Signer, pinned ssh.PublicKey, check func(ssh.PublicKey) error) (*ssh.Client, error) {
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
