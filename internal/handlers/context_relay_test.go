package handlers

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// crTestHandoff isolates a SessionStart from the live session-channel and the
// live /tmp/handoff, then writes one payload for pane %987654.
func crTestHandoff(t *testing.T, body string, written time.Time) string {
	t.Helper()

	dir := t.TempDir()
	origDir := crHandoffDir
	crHandoffDir = dir
	origRead := crReadRedis
	crReadRedis = func(string) map[string]any { return nil }
	t.Cleanup(func() {
		crHandoffDir = origDir
		crReadRedis = origRead
	})
	t.Setenv("TMUX_PANE", "%987654")

	path := filepath.Join(dir, "987654.json")
	raw, err := json.Marshal(map[string]any{
		"handoff_md":  body,
		"source_pane": "pane-1",
		"timestamp":   float64(written.Unix()),
		"role":        "implementer",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

// The bug this replaces: crSessionStart destroyed the payload as it delivered it.
// Delivery must be repeatable and must leave the file where /handoff wrote it.
func TestCrSessionStartRedeliversWithoutConsuming(t *testing.T) {
	_, cleanup := setupPreCompactHome(t)
	defer cleanup()
	path := crTestHandoff(t, "## Goal\nfinish the relay", time.Now())

	first := crSessionStart()
	if !strings.Contains(first.Message, "finish the relay") {
		t.Fatalf("first delivery lost the payload: %q", first.Message)
	}
	if strings.Contains(first.Message, "次交付") {
		t.Errorf("first delivery must carry no repeat prefix: %q", first.Message)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("payload was consumed by delivery: %v", err)
	}

	second := crSessionStart()
	if !strings.Contains(second.Message, "finish the relay") {
		t.Fatalf("second session got nothing: %q", second.Message)
	}
	if !strings.Contains(second.Message, "第 2 次") {
		t.Errorf("redelivery must announce itself: %q", second.Message)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("payload deleted on redelivery: %v", err)
	}
}

// Age stops automatic delivery. It must never delete: a handoff that missed its
// window is still the only copy of that work.
func TestCrSessionStartStalePayloadIsKeptNotDeleted(t *testing.T) {
	_, cleanup := setupPreCompactHome(t)
	defer cleanup()
	path := crTestHandoff(t, "## Goal\nlong forgotten", time.Now().Add(-crHandoffMaxAge-time.Hour))

	res := crSessionStart()
	if res.Message != "" {
		t.Errorf("stale handoff must not be delivered unasked: %q", res.Message)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("stale handoff was deleted instead of skipped: %v", err)
	}
}

func TestCrStaleIgnoresUnreadableTimestamps(t *testing.T) {
	for _, ts := range []string{"", "not-a-time", "0"} {
		if crStale(ts) {
			t.Errorf("crStale(%q) = true; an unknown age must not silence a handoff", ts)
		}
	}
	old := time.Now().Add(-crHandoffMaxAge - time.Hour)
	if !crStale(old.Format(time.RFC3339)) {
		t.Error("an RFC3339 timestamp past the age bound must read as stale")
	}
	if crStale(time.Now().Format(time.RFC3339)) {
		t.Error("a fresh RFC3339 timestamp must not read as stale")
	}
}

// The handoff payload must survive being read: only the delivery record is
// written, so a message that reached nobody can be handed over again.
func TestCrRecordDeliveryCountsRepeatsPerPayload(t *testing.T) {
	home, cleanup := setupPreCompactHome(t)
	defer cleanup()

	if n := crRecordDelivery("7", "handoff body", "1750000000"); n != 1 {
		t.Errorf("first delivery = %d, want 1", n)
	}
	if n := crRecordDelivery("7", "handoff body", "1750000000"); n != 2 {
		t.Errorf("second delivery of same payload = %d, want 2", n)
	}
	if n := crRecordDelivery("7", "a newer handoff", "1750000900"); n != 1 {
		t.Errorf("first delivery of a replaced payload = %d, want 1", n)
	}
	if n := crRecordDelivery("8", "handoff body", "1750000000"); n != 1 {
		t.Errorf("a different pane must have its own ledger, got %d, want 1", n)
	}

	ledger := filepath.Join(home, ".claude", "data", "handoff-delivered", "7.log")
	raw, err := os.ReadFile(ledger)
	if err != nil {
		t.Fatalf("ledger not written: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	if len(lines) != 3 {
		t.Errorf("ledger has %d lines, want 3: %q", len(lines), raw)
	}
	if !strings.HasSuffix(lines[0], "\t1750000000") {
		t.Errorf("ledger line must carry the payload's own timestamp, got %q", lines[0])
	}
}

// A ledger that cannot be written must never withhold the payload.
func TestCrRecordDeliveryFailsOpen(t *testing.T) {
	home, cleanup := setupPreCompactHome(t)
	defer cleanup()

	// Occupy the ledger directory's path with a file so MkdirAll fails.
	blocker := filepath.Join(home, ".claude", "data")
	if err := os.MkdirAll(filepath.Dir(blocker), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(blocker, []byte("not a dir"), 0o644); err != nil {
		t.Fatal(err)
	}

	if n := crRecordDelivery("7", "handoff body", ""); n != 1 {
		t.Errorf("unwritable ledger = %d, want 1 (deliver anyway)", n)
	}
	// Proves the failure branch was the one taken, not a silently working write.
	if _, err := os.Stat(filepath.Join(blocker, "handoff-delivered", "7.log")); err == nil {
		t.Error("ledger was written despite the blocked path — test proves nothing")
	}
}

func TestCrRepeatPrefixOnlyOnRedelivery(t *testing.T) {
	if p := crRepeatPrefix(1); p != "" {
		t.Errorf("first delivery must carry no prefix, got %q", p)
	}
	p := crRepeatPrefix(3)
	if !strings.Contains(p, "第 3 次") || !strings.HasSuffix(p, "\n\n") {
		t.Errorf("redelivery prefix = %q", p)
	}
}

func TestCrSourceTimestampPrefersPayloadTime(t *testing.T) {
	if got := crSourceTimestamp(map[string]any{"timestamp": float64(1750000000)}); got != "1750000000" {
		t.Errorf("float timestamp = %q, want 1750000000", got)
	}
	if got := crSourceTimestamp(map[string]any{"ts": "2026-08-26T00:00:00Z"}); got != "2026-08-26T00:00:00Z" {
		t.Errorf("string ts = %q", got)
	}
	if got := crSourceTimestamp(map[string]any{}); got != "" {
		t.Errorf("missing timestamp = %q, want empty", got)
	}
}
