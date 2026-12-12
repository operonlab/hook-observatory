package handlers

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestSessionChannelTaskEventVisible(t *testing.T) {
	const pane, sender, host = "%5", "pane-5", "mini"
	cases := []struct {
		name string
		task map[string]any
		want bool
	}{
		{"created by this session", map[string]any{"created_by": "pane-5", "target": ""}, true},
		{"untargeted task from another session", map[string]any{"created_by": "pane-9", "target": ""}, false},
		{"targeted at this bare pane", map[string]any{"created_by": "pane-9", "target": "%5"}, true},
		{"targeted at this pane, host-qualified", map[string]any{"created_by": "pane-9", "target": "mini:%5"}, true},
		{"targeted at same pane id on another host", map[string]any{"created_by": "pane-9", "target": "mbp:%5"}, false},
		{"targeted at another pane", map[string]any{"created_by": "pane-9", "target": "%6"}, false},
		{"targeted by sender form", map[string]any{"created_by": "pane-9", "target": "pane-5"}, true},
		{"empty creator never matches an empty sender", map[string]any{"created_by": "", "target": ""}, false},
	}
	for _, c := range cases {
		if got := sessionChannelTaskEventVisible(c.task, pane, sender, host); got != c.want {
			t.Errorf("%s: got %v, want %v", c.name, got, c.want)
		}
	}
	// Outside tmux there is no pane: a targeted task is someone else's.
	if sessionChannelTaskEventVisible(map[string]any{"created_by": "pane-9", "target": "%5"}, "", "pid-1", host) {
		t.Error("session without a pane must not claim a pane-targeted task")
	}
}

func TestSessionChannelFetchTask(t *testing.T) {
	t.Setenv("SESSION_CHANNEL_KEY", "k")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Local-Key") != "k" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if r.URL.Path != "/api/tasks/t-1" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_, _ = w.Write([]byte(`{"id":"t-1","created_by":"pane-5","target":""}`))
	}))
	defer srv.Close()

	ctx := context.Background()
	if task := sessionChannelFetchTask(ctx, srv.Client(), srv.URL, "t-1"); task == nil || task["created_by"] != "pane-5" {
		t.Fatalf("existing task: got %v", task)
	}
	if task := sessionChannelFetchTask(ctx, srv.Client(), srv.URL, "t-missing"); task != nil {
		t.Fatalf("404 must read as unknown (nil), got %v", task)
	}
	srv.Close()
	if task := sessionChannelFetchTask(ctx, srv.Client(), srv.URL, "t-1"); task != nil {
		t.Fatalf("unreachable station must read as unknown (nil), got %v", task)
	}
}

// TestSessionChannelHandleUserPromptSubmitDeadlineCut drives the real
// UserPromptSubmit handler against a session-channel that never responds in
// time. The handler is registered Critical (see session_channel.go init) so
// it has no dispatcher budget of its own — sessionChannelInboxDeadlineMs is
// the only thing standing between a hung station and every prompt stalling.
func TestSessionChannelHandleUserPromptSubmitDeadlineCut(t *testing.T) {
	t.Setenv("SESSION_CHANNEL_KEY", "k")
	t.Setenv("HOME", t.TempDir())
	t.Setenv("TMUX_PANE", "%990101")
	t.Cleanup(func() { _ = os.Remove(sessionChannelCursorPath()) })

	var hits int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&hits, 1)
		select {
		case <-time.After(3 * time.Second):
			_, _ = w.Write([]byte(`{"messages":[]}`))
		case <-r.Context().Done():
			// Client gave up (deadline) — return early so httptest.Close()
			// in the deferred cleanup below does not itself wait out the 3s.
		}
	}))
	defer srv.Close()
	t.Setenv("SESSION_CHANNEL_URL", srv.URL)

	start := time.Now()
	sessionChannelHandleUserPromptSubmit("")
	elapsed := time.Since(start)
	if elapsed >= 2*time.Second {
		t.Fatalf("handler took %v, want < 2s — the deadline should have cut the poll short", elapsed)
	}

	cursor := sessionChannelLoadCursor()
	for _, topic := range sessionChannelInboxTopics {
		if v, ok := cursor[topic]; ok {
			t.Errorf("topic %q cursor advanced to %q despite its fetch never completing", topic, v)
		}
	}

	if got := atomic.LoadInt32(&hits); got > 1 {
		t.Errorf("expected the deadline to stop further topics from being polled at all, server saw %d requests", got)
	}
}

// TestSessionChannelHandleUserPromptSubmitFastServerDelivers is the
// happy-path counterpart to the deadline-cut test above: with a server that
// answers immediately, an item on the first topic is still delivered and its
// cursor still advances — the ctx threading must not change that.
func TestSessionChannelHandleUserPromptSubmitFastServerDelivers(t *testing.T) {
	t.Setenv("SESSION_CHANNEL_KEY", "k")
	t.Setenv("HOME", t.TempDir())
	t.Setenv("TMUX_PANE", "%990102")
	t.Cleanup(func() { _ = os.Remove(sessionChannelCursorPath()) })

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/messages/broadcasts") {
			_, _ = w.Write([]byte(`{"messages":[{"id":"1-0","sender":"pane-other","text":"hi there","tag":"note"}]}`))
			return
		}
		_, _ = w.Write([]byte(`{"messages":[]}`))
	}))
	defer srv.Close()
	t.Setenv("SESSION_CHANNEL_URL", srv.URL)

	result := sessionChannelHandleUserPromptSubmit("")
	if !strings.Contains(result.Text, "hi there") {
		t.Fatalf("expected delivered broadcast item in inbox text, got: %q", result.Text)
	}

	cursor := sessionChannelLoadCursor()
	if cursor["broadcasts"] != "1-0" {
		t.Errorf("expected broadcasts cursor to advance to the last id, got %q", cursor["broadcasts"])
	}
}

// TestSessionChannelInboxLive drives the real handler against the running
// station: a task created by another pane stays out of this pane's inbox, a
// task this pane created shows up. Opt-in because it writes two tasks to the
// shared bus (both cancelled on cleanup).
func TestSessionChannelInboxLive(t *testing.T) {
	if os.Getenv("SC_INBOX_LIVE") != "1" {
		t.Skip("set SC_INBOX_LIVE=1 to run against the live session-channel station")
	}
	home, _ := os.UserHomeDir()
	channel := filepath.Join(home, ".local", "bin", "channel")
	const me, other = "%990002", "%990001"

	// Anchor every topic cursor just before the probes, so older bus traffic
	// cannot push them past the fetch window or the 6-item inbox cap.
	anchor := fmt.Sprintf("%d-0", time.Now().Add(-2*time.Second).UnixMilli())

	run := func(pane string, args ...string) []byte {
		cmd := exec.Command(channel, args...)
		cmd.Env = append(os.Environ(), "TMUX_PANE="+pane)
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("channel %v as %s: %v", args, pane, err)
		}
		return out
	}
	create := func(pane, title string) string {
		out := run(pane, "task", "create", title, "--json")
		var d struct {
			TaskID string `json:"task_id"`
		}
		if err := json.Unmarshal(out, &d); err != nil || d.TaskID == "" {
			t.Fatalf("task create output: %s", out)
		}
		t.Cleanup(func() { _ = exec.Command(channel, "task", "cancel", d.TaskID).Run() })
		return d.TaskID
	}
	t.Setenv("TMUX_PANE", me)
	cursor := map[string]string{}
	for _, topic := range sessionChannelInboxTopics {
		cursor[topic] = anchor
	}
	sessionChannelSaveCursor(cursor)
	t.Cleanup(func() { _ = os.Remove(sessionChannelCursorPath()) })

	foreign := create(other, "inbox-live-probe foreign")
	mine := create(me, "inbox-live-probe mine")
	// Our own create event is skipped as self-sent; another pane claiming the
	// task is the event that must reach us through the created_by lookup.
	run(other, "task", "claim", mine)

	text := sessionChannelHandleUserPromptSubmit("").Text
	if strings.Contains(text, foreign) {
		t.Errorf("foreign untargeted task leaked into inbox:\n%s", text)
	}
	if !strings.Contains(text, mine) {
		t.Errorf("task created by this pane missing from inbox:\n%s", text)
	}
}
