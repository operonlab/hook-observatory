package handlers

import (
	"os"
	"path/filepath"
	"testing"
)

func TestVcRunVerifyRunsCompoundCommands(t *testing.T) {
	// `cd x && …` is the shape .verify.json actually uses. Split by
	// strings.Fields it executed /usr/bin/cd and nothing else: exit 0, empty
	// output, and a pass the gate never measured.
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "marker.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Fails only if the second half of the command really runs.
	res := vcRunVerify([]string{"cd " + dir + " && test ! -f marker.txt"}, dir)
	if len(res) != 1 {
		t.Fatalf("expected 1 result, got %d", len(res))
	}
	if res[0].couldNotRun {
		t.Fatalf("command should have started: %q", res[0].cmd)
	}
	if res[0].passed {
		t.Error("compound command must actually execute: `test ! -f marker.txt` should fail " +
			"because the file exists — a pass here means only `cd` ran")
	}

	// And the passing direction, so the test cannot pass by always failing.
	res2 := vcRunVerify([]string{"cd " + dir + " && test -f marker.txt"}, dir)
	if !res2[0].passed {
		t.Errorf("compound command that should succeed did not: %q", res2[0].output)
	}
}

func TestVcRunVerifyMissingBinaryIsNotAPass(t *testing.T) {
	// /bin/sh exists, so a missing target reports a non-zero exit rather than a
	// spawn failure. Either way it must not read as passed.
	res := vcRunVerify([]string{"/nonexistent/binary/xyzzy --version"}, t.TempDir())
	if len(res) != 1 {
		t.Fatalf("expected 1 result, got %d", len(res))
	}
	if res[0].passed {
		t.Error("missing binary must not count as passed")
	}
}

func TestVcRunVerifySkipsBlankCommands(t *testing.T) {
	res := vcRunVerify([]string{"", "   ", "true"}, t.TempDir())
	if len(res) != 1 {
		t.Fatalf("blank commands should be skipped, got %d results", len(res))
	}
	if !res[0].passed {
		t.Error("`true` should pass")
	}
}
