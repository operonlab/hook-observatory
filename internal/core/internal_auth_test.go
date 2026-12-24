package core

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestInternalAPIKeyReadsEnv(t *testing.T) {
	t.Setenv("CORE_INTERNAL_API_KEY", "  k-123 \n")
	if got := InternalAPIKey(); got != "k-123" {
		t.Errorf("must read and trim the key; got %q", got)
	}
}

func TestInternalAPIKeyEmptyWhenUnset(t *testing.T) {
	t.Setenv("CORE_INTERNAL_API_KEY", "")
	if got := InternalAPIKey(); got != "" {
		t.Errorf("unset must read as empty; got %q", got)
	}
}

func TestSetInternalAuthStampsHeader(t *testing.T) {
	t.Setenv("CORE_INTERNAL_API_KEY", "k-123")
	req, _ := http.NewRequest(http.MethodPost, "http://example.invalid/", nil)
	SetInternalAuth(req)
	if got := req.Header.Get("X-Internal-Key"); got != "k-123" {
		t.Errorf("header must carry the key; got %q", got)
	}
}

// An absent key must leave the header off, not send it empty. An empty header
// is a claim of being internal that the server then has to reject; no header
// is no claim at all.
func TestSetInternalAuthOmitsHeaderWhenNoKey(t *testing.T) {
	t.Setenv("CORE_INTERNAL_API_KEY", "")
	req, _ := http.NewRequest(http.MethodPost, "http://example.invalid/", nil)
	SetInternalAuth(req)
	if _, present := req.Header["X-Internal-Key"]; present {
		t.Errorf("no key must mean no header, got %q", req.Header.Get("X-Internal-Key"))
	}
}

// Measured against a real server rather than against the request object: what
// matters is the bytes that arrive, not what the client believed it set.
func TestPostInternalJSONDeliversHeaderAndBody(t *testing.T) {
	t.Setenv("CORE_INTERNAL_API_KEY", "k-live")

	var gotKey, gotType, gotBody, gotMethod string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotKey = r.Header.Get("X-Internal-Key")
		gotType = r.Header.Get("Content-Type")
		gotMethod = r.Method
		b, _ := io.ReadAll(r.Body)
		gotBody = string(b)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	resp, err := PostInternalJSON(srv.Client(), srv.URL+"/api/memvault/blocks", strings.NewReader(`{"a":1}`))
	if err != nil {
		t.Fatalf("post failed: %v", err)
	}
	defer resp.Body.Close()

	if gotMethod != http.MethodPost {
		t.Errorf("method = %q, want POST", gotMethod)
	}
	if gotKey != "k-live" {
		t.Errorf("server saw X-Internal-Key = %q, want k-live", gotKey)
	}
	if gotType != "application/json" {
		t.Errorf("server saw Content-Type = %q", gotType)
	}
	if gotBody != `{"a":1}` {
		t.Errorf("server saw body = %q", gotBody)
	}
}

// TestNoUnauthenticatedCoreCalls is the gate. The defect was five independent
// call sites into /api/memvault/* written as client.Post(url, ...), a form that
// has no place to put a header — so authentication could not be added to the
// server without breaking every one of them.
//
// Anything reaching a Core endpoint must go through PostInternalJSON or build
// a request and call SetInternalAuth on it.
//
// Two shapes are checked, because the first alone was blind to the second:
//
//   - A bare .Post( has nowhere to put a header at all.
//   - internal/clients/memvault.go already built proper requests and set
//     Content-Type on them, so it looked correct while still sending no
//     credential. Requiring the credential to appear by name is what catches
//     that one.
func TestNoUnauthenticatedCoreCalls(t *testing.T) {
	var noHeaderPossible, noCredentialSent []string
	walkInternalSources(t, func(path, src string) {
		if !strings.Contains(src, "/api/memvault") {
			return
		}
		// The helper defines the sanctioned path; its own doc comment quotes
		// both the offending shape and the route prefix.
		if strings.Contains(src, "func PostInternalJSON(") {
			return
		}
		if strings.Contains(src, ".Post(") {
			noHeaderPossible = append(noHeaderPossible, path)
		}
		if !strings.Contains(src, "SetInternalAuth") && !strings.Contains(src, "PostInternalJSON") {
			noCredentialSent = append(noCredentialSent, path)
		}
	})
	if len(noHeaderPossible) > 0 {
		t.Errorf("client.Post has nowhere to put a header — use core.PostInternalJSON: %v", noHeaderPossible)
	}
	if len(noCredentialSent) > 0 {
		t.Errorf("these reach Core without sending X-Internal-Key.\n"+
			"Call core.SetInternalAuth on the request, or use core.PostInternalJSON.\n"+
			"The memvault routes now require authentication — a call without the\n"+
			"header gets 401, and the hook paths fail open, so the symptom is\n"+
			"silence rather than an error.\n"+
			"Offending files: %v", noCredentialSent)
	}
}
