package voicenotify

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// fakeStation answers /synthesize with code and body, standing in for stations/tts.
func fakeStation(t *testing.T, code int, body string) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(code)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	old := TTSURL
	TTSURL = srv.URL + "/synthesize"
	t.Cleanup(func() { TTSURL = old })
}

// The 2026-10-12 outage: the station's edge engine got a 403 and the hook fell
// through to `say` with nothing saying so. The reason has to come back to Play.
func TestPlayViaServiceReportsStationFailure(t *testing.T) {
	fakeStation(t, 500, `{"detail":"edge-tts failed: Traceback ...\n`+
		`aiohttp.client_exceptions.WSServerHandshakeError: 403, message='Invalid response status', `+
		`url='wss://speech.platform.bing.com/edge/v1?TrustedClientToken=SECRETTOKEN&ConnectionId=1'"}`)

	path, why := playViaService("任務完成")
	if path != "" {
		t.Fatalf("path = %q, want empty on HTTP 500", path)
	}
	for _, want := range []string{"HTTP 500", "403", "Invalid response status"} {
		if !strings.Contains(why, want) {
			t.Errorf("why = %q, missing %q", why, want)
		}
	}
	if strings.Contains(why, "SECRETTOKEN") {
		t.Errorf("why = %q leaks the URL's client token", why)
	}
}

// The token can reach the reason in shapes other than edge-tts's ", url='…'":
// another error format, the station's own 200 {"error": …}, or the new host's
// key parameter. None of them may land in the log.
func TestPlayViaServiceNeverLogsClientToken(t *testing.T) {
	for _, c := range []struct {
		name string
		code int
		body string
	}{
		{"other url format", 403, `{"detail":"403 url: wss://host/?TrustedClientToken=SECRETTOKEN"}`},
		{"lowercase param", 500, `{"detail":"voices/list?trustedclienttoken=SECRETTOKEN failed"}`},
		{"new host key", 429, `{"detail":"429, url='wss://api.msedgeservices.com/v1?Ocp-Apim-Subscription-Key=SECRETTOKEN&ConnectionId=1'"}`},
		{"200 error field", 200, `{"error":"403, url='wss://host/?TrustedClientToken=SECRETTOKEN'"}`},
	} {
		t.Run(c.name, func(t *testing.T) {
			fakeStation(t, c.code, c.body)
			_, why := playViaService("任務完成")
			if why == "" {
				t.Fatal("want a failure reason")
			}
			if strings.Contains(why, "SECRETTOKEN") {
				t.Errorf("why = %q leaks the client token", why)
			}
		})
	}
}

func TestPlayViaServiceReportsJSONError(t *testing.T) {
	fakeStation(t, 200, `{"error":"engine kokoro needs misaki"}`)
	path, why := playViaService("任務完成")
	if path != "" || !strings.Contains(why, "misaki") {
		t.Fatalf("got (%q, %q), want no path and the station's error", path, why)
	}
}

func TestPlayViaServiceUnreachable(t *testing.T) {
	old := TTSURL
	TTSURL = "http://127.0.0.1:1/synthesize"
	t.Cleanup(func() { TTSURL = old })
	path, why := playViaService("任務完成")
	if path != "" || !strings.HasPrefix(why, "unreachable:") {
		t.Fatalf("got (%q, %q), want no path and an unreachable reason", path, why)
	}
}

func TestPlayViaServiceSuccessHasNoReason(t *testing.T) {
	audio := filepath.Join(t.TempDir(), "a.wav")
	if err := os.WriteFile(audio, []byte("RIFF"), 0o644); err != nil {
		t.Fatal(err)
	}
	fakeStation(t, 200, `{"audio_path":"`+audio+`","engine":"edge"}`)
	path, why := playViaService("任務完成")
	if path != audio || why != "" {
		t.Fatalf("got (%q, %q), want (%q, \"\")", path, why, audio)
	}
}
