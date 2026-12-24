package handlers

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
	"time"
)

func TestSessionChannelSendAsync_PostsInProcessWithHeadersAndBody(t *testing.T) {
	const key = "test-local-key"
	t.Setenv("SESSION_CHANNEL_KEY", key)

	type captured struct {
		method, path, header, contentType string
		body                              map[string]any
	}
	got := make(chan captured, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		got <- captured{
			method:      r.Method,
			path:        r.URL.Path,
			header:      r.Header.Get("x-local-key"),
			contentType: r.Header.Get("Content-Type"),
			body:        body,
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	t.Setenv("SESSION_CHANNEL_URL", srv.URL)

	meta := map[string]any{"v": "1", "pane": "pane-9", "tool_name": "Read"}
	sessionChannelSendAsync("agents", "Read ~/x.go", "normal", "tool", meta)

	var c captured
	select {
	case c = <-got:
	default:
		t.Fatal("server received no request: send was not synchronous")
	}

	if c.method != http.MethodPost || c.path != "/api/messages" {
		t.Fatalf("got %s %s, want POST /api/messages", c.method, c.path)
	}
	if c.header != key {
		t.Fatalf("x-local-key = %q, want %q", c.header, key)
	}
	if c.contentType != "application/json" {
		t.Fatalf("Content-Type = %q, want application/json", c.contentType)
	}
	if c.body["topic"] != "agents" {
		t.Fatalf("topic = %v, want agents", c.body["topic"])
	}
	if c.body["text"] != "Read ~/x.go" {
		t.Fatalf("text = %v, want %q", c.body["text"], "Read ~/x.go")
	}
	if c.body["priority"] != "normal" {
		t.Fatalf("priority = %v, want normal", c.body["priority"])
	}
	if c.body["tag"] != "tool" {
		t.Fatalf("tag = %v, want tool", c.body["tag"])
	}
	if !reflect.DeepEqual(c.body["_meta"], map[string]any{"v": "1", "pane": "pane-9", "tool_name": "Read"}) {
		t.Fatalf("_meta = %#v, want %#v", c.body["_meta"], meta)
	}
}

func TestSessionChannelSendAsync_ReturnsWithinBoundWhenServerHangs(t *testing.T) {
	t.Setenv("SESSION_CHANNEL_KEY", "k")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(2 * time.Second)
	}))
	defer srv.Close()
	t.Setenv("SESSION_CHANNEL_URL", srv.URL)

	start := time.Now()
	sessionChannelSendAsync("sessions", "hang probe", "normal", "start", nil)
	if elapsed := time.Since(start); elapsed >= time.Second {
		t.Fatalf("send blocked for %v, want under 1s (300ms bound)", elapsed)
	}
}

func TestSessionChannelSendAsync_UnreachableServerDoesNotPanic(t *testing.T) {
	t.Setenv("SESSION_CHANNEL_KEY", "k")
	// Start and close a server to obtain a port nothing is listening on.
	dead := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	deadURL := dead.URL
	dead.Close()
	t.Setenv("SESSION_CHANNEL_URL", deadURL)

	start := time.Now()
	sessionChannelSendAsync("sessions", "nobody listening", "normal", "stop", nil)
	if elapsed := time.Since(start); elapsed >= time.Second {
		t.Fatalf("send blocked for %v against a dead port, want under 1s", elapsed)
	}
}
