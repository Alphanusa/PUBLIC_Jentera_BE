package service

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/alphanusa/public_jentera_be/internal/modules/push/repository"
)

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
