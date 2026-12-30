package main

import (
	"net"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"
)

// BIND_ADDRESS and the port used to be joined with ":", so an IPv6 address such as
// "::" gave ":::8080", which no listener accepts.
func TestListenAddr(t *testing.T) {
	for _, tc := range []struct {
		host, port, want string
	}{
		{"0.0.0.0", "8080", "0.0.0.0:8080"},
		{"127.0.0.1", "2112", "127.0.0.1:2112"},
		{"::", "8080", "[::]:8080"},
		{"::1", "2112", "[::1]:2112"},
		{"[::]", "8080", "[::]:8080"}, // brackets are accepted
		{"localhost", "8080", "localhost:8080"},
	} {
		got := listenAddr(tc.host, tc.port)
		if got != tc.want {
			t.Errorf("listenAddr(%q, %q) = %q, want %q", tc.host, tc.port, got, tc.want)
		}
		if _, _, err := net.SplitHostPort(got); err != nil {
			t.Errorf("listenAddr(%q, %q) = %q, which does not parse: %v", tc.host, tc.port, got, err)
		}
	}
}

// Fiber listens on tcp4 by default, where "::1" fails and "::" is IPv4 only, so
// the listen settings must name the network for an IPv6 address.
func TestListenConfig(t *testing.T) {
	for host, want := range map[string]string{
		"0.0.0.0":   fiber.NetworkTCP4,
		"127.0.0.1": fiber.NetworkTCP4,
		"localhost": fiber.NetworkTCP4,
		"::":        fiber.NetworkTCP,
		"::1":       fiber.NetworkTCP,
		"[::]":      fiber.NetworkTCP,
	} {
		if got := listenConfig(host).ListenerNetwork; got != want {
			t.Errorf("listenConfig(%q).ListenerNetwork = %q, want %q", host, got, want)
		}
	}
}

// Shutdown used to wait a fixed 10 seconds, so with the default request timeout of
// 30 seconds it cut off requests that were still within their deadline.
func TestShutdownTimeoutFollowsTheRequestTimeout(t *testing.T) {
	for requestTimeout, want := range map[time.Duration]time.Duration{
		30 * time.Second: 30 * time.Second,
		90 * time.Second: 90 * time.Second,
		5 * time.Second:  5 * time.Second,
		0:                10 * time.Second, // no request deadline
	} {
		if got := shutdownTimeout(requestTimeout); got != want {
			t.Errorf("shutdownTimeout(%v) = %v, want %v", requestTimeout, got, want)
		}
	}
}
