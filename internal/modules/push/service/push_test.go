package service

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/alphanusa/public_jentera_be/internal/modules/push/repository"
)

func TestPublicAddress(t *testing.T) {
	for address, want := range map[string]bool{
		"8.8.8.8:443": true, "[2606:4700::1111]:443": true,
		"127.0.0.1:443": false, "10.1.2.3:443": false, "192.168.1.1:443": false, "172.16.0.1:443": false, "169.254.169.254:80": false,
		"100.64.0.1:443": false, "0.0.0.0:443": false, "255.255.255.255:443": false, "224.0.0.1:443": false,
		"[::1]:443": false, "[::]:443": false, "[fd00::1]:443": false, "[fe80::1]:443": false,
		"[::ffff:127.0.0.1]:443": false, "[::7f00:1]:443": false, "[64:ff9b::7f00:1]:443": false, "[2002:7f00:1::]:443": false,
	} {
		if got := publicAddress(address) == nil; got != want {
			t.Errorf("publicAddress(%s) = %t, want %t", address, got, want)
		}
	}
}

// Outside development neither a private address nor plain http is called.
func TestGuard(t *testing.T) {
	called := false
	inside := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { called = true }))
	defer inside.Close()
	s := New(nil, nil, "https://jentera.example.com", false)
	req, _ := http.NewRequestWithContext(context.Background(), http.MethodPost, inside.URL, nil)
	if res, err := s.client.Do(req); err == nil {
		_ = res.Body.Close()
		t.Error("called an address inside the network")
	}
	if called {
		t.Error("the request arrived")
	}
	for _, endpoint := range []string{"http://push.example.com/x", "file:///etc/passwd", "https://", "https://a:b@push.example.com/", "x"} {
		if s.Subscribe(context.Background(), &repository.Subscription{Endpoint: endpoint}) == nil {
			t.Errorf("accepted %q", endpoint)
		}
	}
}
