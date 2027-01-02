package controller

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	fastws "github.com/fasthttp/websocket"
)

// The PC learns why its connection ends, even when Jentera is sending something just then.
func TestAgentStreamClose(t *testing.T) {
	closed := make(chan struct{})
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := (&fastws.Upgrader{}).Upgrade(w, r, nil)
		if err != nil {
			t.Error(err)
			return
		}
		defer func() { _ = conn.Close() }()
		stream := &agentStream{Conn: conn}
		go func() { _, _ = stream.Write(make([]byte, 64<<20)) }() // more than the sockets hold
		time.Sleep(200 * time.Millisecond)
		_ = stream.Close()
		close(closed)
		_ = conn.WriteControl(fastws.CloseMessage, fastws.FormatCloseMessage(4401, ""), time.Now().Add(time.Second))
	}))
	defer api.Close()
	conn, _, err := fastws.DefaultDialer.Dial("ws"+strings.TrimPrefix(api.URL, "http"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	<-closed // until then the write is blocked
	for err == nil {
		_, _, err = conn.ReadMessage()
	}
	if !fastws.IsCloseError(err, 4401) {
		t.Errorf("the connection ended with %v, want 4401", err)
	}
}
