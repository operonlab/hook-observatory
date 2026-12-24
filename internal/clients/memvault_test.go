package clients

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// MemvaultClient built well-formed requests and set Content-Type on them, so
// it read as correct while sending no credential at all — the source-shape
// gate in internal/core is blind to that on its own. These measure what the
// server receives.
//
// Both exported calls are covered because they take different routes to the
// wire (post() builds a POST, UpdateBlock() builds a PATCH); they happen to
// share do() today, and these tests are what keeps a future third method from
// quietly bypassing it.

func newTestClient(t *testing.T, capture func(*http.Request)) *MemvaultClient {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		capture(r)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	t.Cleanup(srv.Close)
	return &MemvaultClient{baseURL: srv.URL, http: srv.Client()}
}

func TestExtractSendsInternalKey(t *testing.T) {
	t.Setenv("CORE_INTERNAL_API_KEY", "k-extract")
	var got, gotPath string
	c := newTestClient(t, func(r *http.Request) {
		got = r.Header.Get("X-Internal-Key")
		gotPath = r.URL.Path
	})

	if _, err := c.Extract("body", "note", []string{"t"}); err != nil {
		t.Fatalf("extract: %v", err)
	}
	if gotPath != "/api/memvault/extract" {
		t.Errorf("path = %q", gotPath)
	}
	if got != "k-extract" {
		t.Errorf("server saw X-Internal-Key=%q, want k-extract", got)
	}
}

func TestUpdateBlockSendsInternalKey(t *testing.T) {
	t.Setenv("CORE_INTERNAL_API_KEY", "k-patch")
	var got, gotMethod string
	c := newTestClient(t, func(r *http.Request) {
		got = r.Header.Get("X-Internal-Key")
		gotMethod = r.Method
	})

	if _, err := c.UpdateBlock("abc", map[string]any{"topic": "x"}); err != nil {
		t.Fatalf("update: %v", err)
	}
	if gotMethod != http.MethodPatch {
		t.Errorf("method = %q, want PATCH", gotMethod)
	}
	if got != "k-patch" {
		t.Errorf("server saw X-Internal-Key=%q, want k-patch", got)
	}
}

func TestNoKeyMeansNoHeader(t *testing.T) {
	t.Setenv("CORE_INTERNAL_API_KEY", "")
	var present bool
	c := newTestClient(t, func(r *http.Request) {
		_, present = r.Header["X-Internal-Key"]
	})

	if _, err := c.Extract("body", "note", nil); err != nil {
		t.Fatalf("extract: %v", err)
	}
	if present {
		t.Error("no configured key must send no header at all")
	}
}
