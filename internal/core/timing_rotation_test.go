package core

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestHandlerTimingsRotatesAtCap drives recordHandlerTiming past a lowered cap
// and checks the rotation contract: the first rotation moves the live file to
// .1 and leaves a fresh live file under the cap; the second rotation replaces
// .1 with newer content.
func TestHandlerTimingsRotatesAtCap(t *testing.T) {
	freshSpool(t)
	prev := timingsMaxBytes
	timingsMaxBytes = 200
	t.Cleanup(func() { timingsMaxBytes = prev })

	spool := Cfg().GetSpoolDir()
	live := filepath.Join(spool, "handler-timings.jsonl")
	rotated := filepath.Join(spool, timingsRotatedName)
	entry := Entry{ModuleName: "rotation-test"}

	// writeUntilRotated appends with the given tool name until .1 exists with
	// the expected marker, or fails after a bounded number of writes.
	writeUntil := func(tool string, done func() bool) {
		t.Helper()
		for i := 0; i < 50; i++ {
			recordHandlerTiming("PreToolUse", entry, tool, time.Millisecond)
			if done() {
				return
			}
		}
		t.Fatalf("rotation did not happen within 50 writes (tool=%s)", tool)
	}

	// Phase 1: first rotation creates .1 and the live file is back under the cap.
	writeUntil("gen1", func() bool {
		_, err := os.Stat(rotated)
		return err == nil
	})
	firstGen, err := os.ReadFile(rotated)
	if err != nil {
		t.Fatalf("rotated file unreadable: %v", err)
	}
	if !strings.Contains(string(firstGen), `"gen1"`) {
		t.Fatalf("rotated file does not hold the first generation: %q", firstGen)
	}
	info, err := os.Stat(live)
	if err != nil {
		t.Fatalf("live file missing after rotation: %v", err)
	}
	if info.Size() >= timingsMaxBytes {
		t.Fatalf("live file is %d bytes after rotation, want < %d", info.Size(), timingsMaxBytes)
	}

	// Phase 2: a second rotation replaces .1 with the newer generation.
	writeUntil("gen2", func() bool {
		cur, err := os.ReadFile(rotated)
		return err == nil && string(cur) != string(firstGen)
	})
	secondGen, err := os.ReadFile(rotated)
	if err != nil {
		t.Fatalf("rotated file unreadable after second rotation: %v", err)
	}
	if string(secondGen) == string(firstGen) {
		t.Fatal(".1 was not replaced by the second rotation")
	}
	if !strings.Contains(string(secondGen), `"gen2"`) {
		t.Fatalf("second rotation did not carry the newer generation: %q", secondGen)
	}
}
