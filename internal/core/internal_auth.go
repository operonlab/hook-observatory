package core

import (
	"io"
	"net/http"
	"os"
	"strings"
)

// internalAuthHeader is the header Core's SessionMiddleware inspects to
// recognise a caller as internal (SDK / MCP / CLI / hooks) rather than a
// browser session.
const internalAuthHeader = "X-Internal-Key"

// InternalAPIKey returns the shared internal credential, or "" when the
// process was not given one.
//
// Same source as core/src/modules/memvault/recall_text/builder.py:291, so the
// Go and Python callers cannot drift onto different variables.
func InternalAPIKey() string {
	return strings.TrimSpace(os.Getenv("CORE_INTERNAL_API_KEY"))
}

// SetInternalAuth stamps the internal credential onto a request when one is
// available.
//
// A missing key leaves the header off entirely rather than sending it empty:
// an absent header reads as "no claim of being internal", while an empty one
// is a claim the server has to evaluate and reject, which is a worse thing to
// put in a log.
func SetInternalAuth(req *http.Request) {
	if key := InternalAPIKey(); key != "" {
		req.Header.Set(internalAuthHeader, key)
	}
}

// PostInternalJSON POSTs to a Core endpoint with the internal credential
// attached.
//
// It exists because the hook binary's calls into /api/memvault/* were written
// as plain client.Post(...), which cannot carry a header. Four routes were
// therefore left unauthenticated on the server side so the hooks would keep
// working, a deferral that stood from 2026-06-10 to 2026-08-27.
//
// Those routes now require authentication. The order mattered: every caller
// had to be able to send the credential before the server could start
// demanding it, and this function is the Go half of that. The hook paths fail
// open on >=400, so a call that loses its header does not raise — recall just
// silently stops arriving.
func PostInternalJSON(client *http.Client, url string, body io.Reader) (*http.Response, error) {
	req, err := http.NewRequest(http.MethodPost, url, body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	SetInternalAuth(req)
	return client.Do(req)
}
