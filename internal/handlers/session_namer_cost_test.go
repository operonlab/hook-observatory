package handlers

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// The UserPromptSubmit namer entry is registered Critical (no 5s budget), so
// its price has to be measured rather than asserted. Worst case per prompt: a
// full registry load plus a scan of every live session record that never
// finds a match (no marker written, so it repeats on every prompt).
func TestSessionNamerColorHintCostPerPrompt(t *testing.T) {
	dir := withSessionNamerHome(t)
	registryPath := sessionNamerRegistryPathFor(dir)
	for i := 0; i < 200; i++ {
		sessionNamerRecordSuccess(registryPath, fmt.Sprintf("sess-bulk-%d", i), "fix-something", "")
	}
	sessionsDir := sessionNamerSessionsDirFor(dir)
	for i := 0; i < 30; i++ {
		writeSessionRecord(t, sessionsDir, fmt.Sprintf("%d.json", 5000+i), fmt.Sprintf("other-%d", i), "derived")
	}
	sessionNamerRecordSuccess(registryPath, "sess-cost-probe", "fix-token-expiry", "")
	t.Setenv("CLAUDE_CODE_SESSION_ID", "sess-cost-probe")

	handler := func() {
		if res := sessionNamerHandleColorHint("UserPromptSubmit", "", nil, ""); res.SessionTitle != "" {
			t.Fatalf("unexpected title with no matching session record: %q", res.SessionTitle)
		}
	}
	// The work the handler cannot avoid: read and decode the registry and every
	// session record. A wall-clock ceiling alone measured the machine, not this
	// code: with packages running in parallel on a loaded host the unchanged
	// handler took 12 ms a prompt against the old 5 ms ceiling. Contention slows
	// both sides alike, so the ratio holds still; an order-of-magnitude
	// regression (a subprocess, a network call, a transcript walk) moves it.
	baseline := func() {
		if b, err := os.ReadFile(registryPath); err == nil {
			var v map[string]any
			_ = json.Unmarshal(b, &v)
		}
		entries, _ := os.ReadDir(sessionsDir)
		for _, e := range entries {
			if b, err := os.ReadFile(filepath.Join(sessionsDir, e.Name())); err == nil {
				var v map[string]any
				_ = json.Unmarshal(b, &v)
			}
		}
	}

	// Interleaved batches see the same contention; the fastest batch of each is
	// the one least disturbed, since interference only ever adds time.
	const batches, n = 7, 30
	h, base := time.Duration(math.MaxInt64), time.Duration(math.MaxInt64)
	timeBatch := func(f func()) time.Duration {
		start := time.Now()
		for i := 0; i < n; i++ {
			f()
		}
		return time.Since(start) / n
	}
	for b := 0; b < batches; b++ {
		h = min(h, timeBatch(handler))
		base = min(base, timeBatch(baseline))
	}
	ratio := float64(h) / float64(base)
	t.Logf("per-prompt cost %v, baseline %v, ratio %.2f (registry of 201, 30 unmatched session records)", h, base, ratio)

	if ratio > sessionNamerCostRatioCeiling {
		t.Errorf("per-prompt cost %v is %.1fx the bare read of its own inputs (ceiling %.0fx). "+
			"This handler is Critical and therefore exempt from the dispatcher budget; "+
			"that exemption is only defensible while it does no more than that.",
			h, ratio, sessionNamerCostRatioCeiling)
	}
}

// Measured 2026-12-08: 0.96-0.99 idle and 0.85-1.75 with eight copies at background
// QoS (where the old 5 ms wall-clock ceiling failed all eight at 12 ms); one spawned
// subprocess per prompt gives 4.7 and a tenfold registry read 4.8. 3 sits between.
const sessionNamerCostRatioCeiling = 3.0
