package handlers

import (
	"os"
	"path/filepath"
	"testing"
)

func TestAutoFormatPrefersProjectLocalBiome(t *testing.T) {
	dir := t.TempDir()
	binDir := filepath.Join(dir, "node_modules", ".bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	local := filepath.Join(binDir, "biome")
	if err := os.WriteFile(local, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatalf("write: %v", err)
	}

	if got := autoFormatFindBiomeBin(dir); got != local {
		t.Errorf("project-local biome should win, got %q want %q", got, local)
	}
}

func TestAutoFormatIgnoresLocalBiomeDirectory(t *testing.T) {
	// Edge: a directory named "biome" must not be returned as the binary.
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "node_modules", ".bin", "biome"), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}

	got := autoFormatFindBiomeBin(dir)
	if got == filepath.Join(dir, "node_modules", ".bin", "biome") {
		t.Error("a directory was returned as the biome binary")
	}
}

// Pins the fallback to tools.biome. The configured value is forced to a
// non-empty path on purpose: with the real config at "auto" and biome absent
// from PATH the lookup returns "", which any broken implementation also
// returns, and the assertion would pass on nothing.
func TestAutoFormatFallsBackToConfiguredTool(t *testing.T) {
	const configured = "/opt/somewhere/biome"
	orig := autoFormatBiomeFromConfig
	t.Cleanup(func() { autoFormatBiomeFromConfig = orig })
	autoFormatBiomeFromConfig = func() string { return configured }

	dir := t.TempDir() // no node_modules/.bin/biome here

	if got := autoFormatFindBiomeBin(dir); got != configured {
		t.Errorf("fallback should defer to tools.biome, got %q want %q", got, configured)
	}
}
