package common

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func withCentrifugo(t *testing.T, handler http.HandlerFunc) {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	saved := ENV
	t.Cleanup(func() { ENV = saved })
	ENV.CENTRIFUGO_API_URL = srv.URL + "/api"
	ENV.CENTRIFUGO_API_KEY = "test-api-key"
	ENV.CENTRIFUGO_TOKEN_HMAC_SECRET_KEY = "test-hmac-secret"
}

func TestCentrifugoPublish(t *testing.T) {
	var gotKey, gotPath, gotBody string
	withCentrifugo(t, func(w http.ResponseWriter, r *http.Request) {
		gotKey, gotPath = r.Header.Get("X-API-Key"), r.URL.Path
		body, _ := io.ReadAll(r.Body)
		gotBody = string(body)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"result":{}}`))
	})

	if err := NewCentrifugo().Publish(t.Context(), "template:changes", map[string]string{"action": "created"}); err != nil {
		t.Fatalf("publish failed: %v", err)
	}
	if gotKey != "test-api-key" || gotPath != "/api/publish" {
		t.Errorf("sent X-API-Key=%q to %q", gotKey, gotPath)
	}
	if !strings.Contains(gotBody, `"channel":"template:changes"`) || !strings.Contains(gotBody, `"action":"created"`) {
		t.Errorf("unexpected body %s", gotBody)
	}
}

func TestCentrifugoPublishErrorInBody(t *testing.T) {
	withCentrifugo(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"error":{"code":102,"message":"unknown channel"}}`)) // still HTTP 200
	})

	err := NewCentrifugo().Publish(t.Context(), "nope:x", "data")
	if err == nil || !strings.Contains(err.Error(), "unknown channel") {
		t.Fatalf("want unknown channel error, got %v", err)
	}
}

func TestCentrifugoPublishDisabled(t *testing.T) {
	called := false
	withCentrifugo(t, func(w http.ResponseWriter, r *http.Request) { called = true })
	ENV.CENTRIFUGO_API_KEY = ""

	if err := NewCentrifugo().Publish(t.Context(), "template:changes", "data"); err != nil || called {
		t.Fatalf("disabled publish: err=%v, called=%v; want nil and no request", err, called)
	}
}
