package core

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"
)

func noticeSinkEnabled() bool { return os.Getenv("HOOK_NOTICES_SINK") == "1" }

func noticeSinkPath() (string, bool) {
	session := ClaudeSessionID()
	if session == "" || strings.ContainsAny(session, `/\`) || strings.Contains(session, "..") {
		return "", false
	}
	dir := os.Getenv("HOOK_NOTICES_DIR")
	if dir == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", false
		}
		dir = filepath.Join(home, ".claude", "data", "hook-notices")
	}
	return filepath.Join(dir, session+".jsonl"), true
}

func noticeSinkDir(path string) string { return filepath.Dir(path) }

func writeNotices(eventType string, msgs []noticeMsg) error {
	path, ok := noticeSinkPath()
	if !ok {
		return errors.New("notice sink path unavailable")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	var lines []byte
	for _, m := range sortMessages(msgs) {
		level := "info"
		if m.Level >= LevelAlert {
			level = "alert"
		}
		line, err := json.Marshal(struct {
			TS    string `json:"ts"`
			Event string `json:"event"`
			Level string `json:"level"`
			Text  string `json:"text"`
		}{time.Now().UTC().Format(time.RFC3339), eventType, level, m.Text})
		if err != nil {
			_ = f.Close()
			return err
		}
		lines = append(lines, line...)
		lines = append(lines, '\n')
	}
	_, writeErr := f.Write(lines)
	closeErr := f.Close()
	if writeErr != nil {
		return writeErr
	}
	return closeErr
}

// ponytail: 7-day age prune on SessionStart, cap by count if the dir grows
func pruneNotices(dir string, now time.Time) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, entry := range entries {
		if entry.IsDir() || filepath.Ext(entry.Name()) != ".jsonl" {
			continue
		}
		info, err := entry.Info()
		if err == nil && info.ModTime().Before(now.Add(-7*24*time.Hour)) {
			_ = os.Remove(filepath.Join(dir, entry.Name()))
		}
	}
}
