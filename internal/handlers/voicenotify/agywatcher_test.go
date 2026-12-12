package voicenotify

import (
	"os"
	"path/filepath"
	"testing"
)

// realAgyStopLine is the exact turn-end line agy writes (from a captured log).
const realAgyStopLine = `I0614 17:24:15.577133 77460 json_hook_caller.go:144] JSON hook "jsonhook__hook-observatory_Stop_0_0": executing command` + "\n"

// realAgySubagentStopLine must NOT fire — its hook name embeds "SubagentStop",
// which contains "Stop_0_0" but not the leading-underscore "_Stop_0_0".
const realAgySubagentStopLine = `I0614 17:24:10.000000 77460 json_hook_caller.go:144] JSON hook "jsonhook__hook-observatory_SubagentStop_0_0": executing command` + "\n"

func writeTmp(t *testing.T, content string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "cli-test.log")
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatalf("write tmp: %v", err)
	}
	return p
}

func TestScanAgyTail_FiresOnStopMarker(t *testing.T) {
	p := writeTmp(t, "some boot line\n"+realAgyStopLine+"trailing noise\n")
	var fires int
	var off int64
	scanAgyTail(p, &off, func() { fires++ })

	if fires != 1 {
		t.Fatalf("expected 1 fire on Stop_0_0 marker, got %d", fires)
	}
	fi, _ := os.Stat(p)
	if off != fi.Size() {
		t.Fatalf("offset should advance to EOF (%d), got %d", fi.Size(), off)
	}
}

func TestScanAgyTail_IgnoresSubagentStop(t *testing.T) {
	p := writeTmp(t, realAgySubagentStopLine)
	var fires int
	var off int64
	scanAgyTail(p, &off, func() { fires++ })

	if fires != 0 {
		t.Fatalf("SubagentStop must not fire completion TTS, got %d fires", fires)
	}
}

func TestScanAgyTail_PartialLineNotConsumed(t *testing.T) {
	// A marker line still being written (no trailing newline yet) must not be
	// consumed — otherwise we'd both miss the fire AND skip it on the next pass.
	partial := `I0614 ... json_hook_caller.go:144] JSON hook "jsonhook__hook-observatory_Stop_0_0": executing comm` // no \n, truncated
	p := writeTmp(t, partial)
	var fires int
	var off int64
	scanAgyTail(p, &off, func() { fires++ })

	if fires != 0 {
		t.Fatalf("partial line must not fire, got %d", fires)
	}
	if off != 0 {
		t.Fatalf("offset must not advance past a partial line, got %d", off)
	}

	// Now agy finishes the line (adds the rest + newline). Re-scan from offset.
	if err := os.WriteFile(p, []byte(realAgyStopLine), 0o644); err != nil {
		t.Fatal(err)
	}
	scanAgyTail(p, &off, func() { fires++ })
	if fires != 1 {
		t.Fatalf("completed line should fire exactly once, got %d", fires)
	}
}

func TestScanAgyTail_OffsetSkipsAlreadyRead(t *testing.T) {
	// Second scan from the advanced offset must not re-fire the same marker.
	p := writeTmp(t, realAgyStopLine)
	var fires int
	var off int64
	scanAgyTail(p, &off, func() { fires++ })
	scanAgyTail(p, &off, func() { fires++ }) // nothing new appended

	if fires != 1 {
		t.Fatalf("marker must fire once across repeated scans, got %d", fires)
	}
}
