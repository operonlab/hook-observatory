// Package handlers — cleanup_versions.go
// SessionStart handler.
// Scans ~/.local/share/claude/versions/, keeps the current version
// (symlink target of ~/.local/bin/claude), deletes the rest.
package handlers

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/joneshong/hook-observatory/internal/core"
)

func init() {
	core.Register("SessionStart", core.Entry{
		Matcher:    "",
		Handler:    cleanupVersionsHandle,
		Critical:   false,
		ModuleName: "maintenance",
	})
}

func cleanupVersionsHandle(_, _ string, _ map[string]any, _ string) core.HookResult {
	home, err := os.UserHomeDir()
	if err != nil {
		return core.Allow()
	}

	versionsDir := filepath.Join(home, ".local", "share", "claude", "versions")
	claudeBin := filepath.Join(home, ".local", "bin", "claude")

	// Nothing to clean is not news. A handler that reports its own no-ops
	// every session trains the operator to skim past the session banner, and
	// the handlers with something real to say are in that same banner.
	if _, err := os.Stat(versionsDir); err != nil {
		return core.Allow()
	}

	current, _ := filepath.EvalSymlinks(claudeBin)

	entries, err := os.ReadDir(versionsDir)
	if err != nil {
		return core.Allow()
	}

	removed := 0
	var freedBytes int64

	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		path := filepath.Join(versionsDir, entry.Name())
		if path == current {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			continue
		}
		size := info.Size()
		if err := os.Remove(path); err != nil {
			continue
		}
		removed++
		// Summed, not listed: the old message concatenated each file's size
		// into "12M 8M 5M", which reads as a total and is not one.
		freedBytes += size
	}

	if removed == 0 {
		return core.Allow()
	}
	return core.Notice{
		Tag:    "cleanup-versions",
		Level:  core.LevelInfo,
		Head:   fmt.Sprintf("清掉 %d 個舊版本", removed),
		Detail: "釋出 " + cleanupVersionsHumanSize(freedBytes),
	}.Result()
}

func cleanupVersionsHumanSize(nbytes int64) string {
	units := []string{"B", "K", "M", "G"}
	f := float64(nbytes)
	for _, unit := range units {
		if f < 1024 {
			return fmt.Sprintf("%.0f%s", f, unit)
		}
		f /= 1024
	}
	return fmt.Sprintf("%.0fT", f)
}
