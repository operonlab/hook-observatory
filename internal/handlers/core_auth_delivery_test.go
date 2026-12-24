package handlers

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"
)

// The gate in internal/core checks the shape of the source. These check the
// bytes that arrive: each handler's real call path is pointed at a live server
// and the header it actually sent is read off the request.
//
// Source-shape and delivery are different claims. A call could route through
// PostInternalJSON and still lose the header to a redirect, a rewritten
// request, or a caller that builds its own. Only the server can settle it.

// captureServer records the X-Internal-Key of every request it receives.
type captureServer struct {
	*httptest.Server
	mu     sync.Mutex
	keys   []string
	bodies []string
	hits   int
}

func newCaptureServer(t *testing.T, status int) *captureServer {
	t.Helper()
	cs := &captureServer{}
	cs.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		cs.mu.Lock()
		cs.keys = append(cs.keys, r.Header.Get("X-Internal-Key"))
		cs.bodies = append(cs.bodies, string(body))
		cs.hits++
		cs.mu.Unlock()
		w.WriteHeader(status)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	t.Cleanup(cs.Close)
	return cs
}

func (cs *captureServer) bodyAt(index int) string {
	cs.mu.Lock()
	defer cs.mu.Unlock()
	return cs.bodies[index]
}

func (cs *captureServer) seen() (int, []string) {
	cs.mu.Lock()
	defer cs.mu.Unlock()
	out := make([]string, len(cs.keys))
	copy(out, cs.keys)
	return cs.hits, out
}

func (cs *captureServer) waitForHits(t *testing.T, want int) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if n, _ := cs.seen(); n >= want {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	n, _ := cs.seen()
	t.Fatalf("server saw %d requests, wanted %d", n, want)
}

func TestSkillTrackerSendsInternalKey(t *testing.T) {
	cs := newCaptureServer(t, http.StatusCreated)
	t.Setenv("CORE_INTERNAL_API_KEY", "k-skill")

	status := skillTrackerPost(cs.URL+"/api/memvault/kg/skills/invoke", []byte(`{"a":1}`), 3*time.Second)
	if status != http.StatusCreated {
		t.Fatalf("post status = %d", status)
	}

	cs.waitForHits(t, 1)
	_, keys := cs.seen()
	if keys[0] != "k-skill" {
		t.Errorf("server saw X-Internal-Key=%q, want k-skill", keys[0])
	}
}

// externalRecall is not registered right now (disabled 2026-06-16, kept for
// revert). It is covered anyway: a reverted handler that silently lost its
// credential would be a worse surprise than a failing test today.
func TestExternalRecallSendsInternalKey(t *testing.T) {
	cs := newCaptureServer(t, http.StatusOK)
	t.Setenv("CORE_INTERNAL_API_KEY", "k-recall")

	orig := recallEndpoint
	recallEndpoint = cs.URL + "/api/memvault/recall/text"
	t.Cleanup(func() { recallEndpoint = orig })

	externalRecall("UserPromptSubmit", "", nil, `{"prompt":"hello"}`)

	cs.waitForHits(t, 1)
	_, keys := cs.seen()
	if keys[0] != "k-recall" {
		t.Errorf("server saw X-Internal-Key=%q, want k-recall", keys[0])
	}
}

func TestExternalRecallForwardsEntrypoint(t *testing.T) {
	for _, tc := range []struct {
		name       string
		entrypoint string
		raw        string
		wantRaw    bool
	}{
		{name: "entrypoint on object", entrypoint: "sdk-cli", raw: `{"prompt":"hello"}`},
		{name: "empty entrypoint preserves bytes", raw: `{"prompt":"hello", "spacing": true}`, wantRaw: true},
		{name: "non-object preserves bytes", entrypoint: "sdk-cli", raw: "not json", wantRaw: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cs := newCaptureServer(t, http.StatusOK)
			t.Setenv("CLAUDE_CODE_ENTRYPOINT", tc.entrypoint)

			orig := recallEndpoint
			recallEndpoint = cs.URL + "/api/memvault/recall/text"
			t.Cleanup(func() { recallEndpoint = orig })

			externalRecall("UserPromptSubmit", "", nil, tc.raw)
			cs.waitForHits(t, 1)
			body := cs.bodyAt(0)
			if tc.wantRaw {
				if body != tc.raw {
					t.Errorf("server body = %q, want byte-identical %q", body, tc.raw)
				}
				return
			}
			var got map[string]any
			if err := json.Unmarshal([]byte(body), &got); err != nil {
				t.Fatalf("server body is not JSON: %v (%q)", err, body)
			}
			if got["entrypoint"] != tc.entrypoint || got["prompt"] != "hello" {
				t.Errorf("server JSON = %#v, want prompt and entrypoint", got)
			}
		})
	}
}

// With no key configured the header must be absent rather than empty — the
// server should see no claim of being internal at all.
func TestNoKeyMeansNoHeaderOnTheWire(t *testing.T) {
	cs := newCaptureServer(t, http.StatusCreated)
	t.Setenv("CORE_INTERNAL_API_KEY", "")

	skillTrackerPost(cs.URL+"/api/memvault/blocks", []byte(`{}`), 3*time.Second)

	cs.waitForHits(t, 1)
	_, keys := cs.seen()
	if keys[0] != "" {
		t.Errorf("no configured key must send no header, server saw %q", keys[0])
	}
}
