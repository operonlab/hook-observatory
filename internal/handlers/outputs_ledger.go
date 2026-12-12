package handlers

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/joneshong/hook-observatory/internal/core"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

type outputRecord struct {
	ID        string `json:"id"`
	CreatedAt string `json:"created_at"`
	Path      string `json:"path"`
	Realpath  string `json:"realpath"`
	Size      int64  `json:"size"`
	MtimeNS   int64  `json:"mtime_ns"`
	Dev       uint64 `json:"dev"`
	Ino       uint64 `json:"ino"`
	MediaType string `json:"media_type"`
	Caption   string `json:"caption"`
	SessionID string `json:"session_id"`
	ToolUseID string `json:"tool_use_id"`
	TmuxPane  string `json:"tmux_pane"`
	Cwd       string `json:"cwd"`
	Source    string `json:"source"`
}

func init() { registerOutputsLedger() }

// Bookkeeping like the other telemetry handlers, so it rides that switch instead of a module of its own.
func registerOutputsLedger() {
	core.Register("PostToolUse", core.Entry{Matcher: "SendUserFile", Handler: outputsLedgerHandle, ModuleName: "telemetry"})
}
func outputsLedgerHandle(_, toolName string, _ map[string]any, raw string) (result core.HookResult) {
	result = core.Allow()
	defer func() {
		if v := recover(); v != nil {
			slog.Warn("outputs ledger panic", "panic", v)
			result = core.Allow()
		}
	}()
	if toolName != "SendUserFile" {
		return
	}
	var p struct {
		SessionID    string `json:"session_id"`
		Cwd          string `json:"cwd"`
		ToolUseID    string `json:"tool_use_id"`
		ToolResponse struct {
			Caption     string `json:"caption"`
			Attachments []struct {
				Path          string `json:"path"`
				PathValidated bool   `json:"pathValidated"`
				MediaType     string `json:"media_type"`
			} `json:"attachments"`
		} `json:"tool_response"`
	}
	if json.Unmarshal([]byte(raw), &p) != nil {
		return
	}
	var lost []string
	var lastErr error
	for _, a := range p.ToolResponse.Attachments {
		if !a.PathValidated || !filepath.IsAbs(a.Path) {
			continue
		}
		real, err := filepath.EvalSymlinks(a.Path)
		if err != nil {
			continue
		}
		info, err := os.Stat(a.Path)
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		st, ok := info.Sys().(*syscall.Stat_t)
		if !ok {
			continue
		}
		id, err := outputUUIDv7()
		if err != nil {
			slog.Warn("outputs id", "err", err)
			continue
		}
		rec := outputRecord{ID: id, CreatedAt: time.Now().UTC().Format(time.RFC3339Nano), Path: a.Path, Realpath: real, Size: info.Size(), MtimeNS: info.ModTime().UnixNano(), Dev: uint64(st.Dev), Ino: uint64(st.Ino), MediaType: a.MediaType, Caption: p.ToolResponse.Caption, SessionID: p.SessionID, ToolUseID: p.ToolUseID, TmuxPane: os.Getenv("TMUX_PANE"), Cwd: p.Cwd, Source: "send"}
		line, err := json.Marshal(rec)
		if err != nil {
			continue
		}
		line = append(line, '\n')
		if err = appendOutputLine(outputLedgerPath(), line); err != nil {
			slog.Warn("outputs ledger append", "err", err)
			lost = append(lost, filepath.Base(a.Path))
			lastErr = err
		}
	}
	if len(lost) > 0 {
		// The slog line above goes to hook stderr, which nobody reads; a send
		// missing from the ledger is invisible in the web UI, so say it here.
		return core.Notice{
			Tag:    "outputs-ledger",
			Level:  core.LevelAlert,
			Head:   fmt.Sprintf("%d 個傳檔沒記進 ledger", len(lost)),
			Detail: strings.Join(lost, ", ") + "：" + lastErr.Error(),
		}.Result()
	}
	return
}
func outputUUIDv7() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	ms := uint64(time.Now().UnixMilli())
	for i := 5; i >= 0; i-- {
		b[i] = byte(ms)
		ms >>= 8
	}
	b[6] = (b[6] & 0x0f) | 0x70
	b[8] = (b[8] & 0x3f) | 0x80
	return hex.EncodeToString(b[:]), nil
}
func outputLedgerPath() string {
	if p := os.Getenv("AGENT_OUTPUTS_LEDGER"); p != "" {
		return p
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".local/state/agent-outputs/ledger.jsonl")
}

// The lock is held for microseconds, so a writer waiting longer than that is
// waiting on a holder the host has stalled (swap, a saturated CPU). 50 ms lost
// records under exactly that load. A second per attachment still fits several
// attachments inside the 5 s PostToolUse budget.
var outputsLedgerLockWait = time.Second

func appendOutputLine(path string, line []byte) error {
	if path == "" {
		return errors.New("empty ledger path")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR|os.O_APPEND, 0600)
	if err != nil {
		return err
	}
	defer f.Close()
	deadline := time.Now().Add(outputsLedgerLockWait)
	for {
		err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			break
		}
		if err != syscall.EWOULDBLOCK && err != syscall.EAGAIN {
			return err
		}
		if time.Now().After(deadline) {
			return errors.New("ledger lock timeout")
		}
		time.Sleep(time.Millisecond)
	}
	defer syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	end, err := f.Seek(0, io.SeekEnd)
	if err != nil {
		return err
	}
	if end > 0 {
		var last [1]byte
		if _, err = f.ReadAt(last[:], end-1); err != nil {
			return err
		}
		if last[0] != '\n' {
			if _, err = f.Write([]byte{'\n'}); err != nil {
				return err
			}
		}
	}
	n, err := f.Write(line)
	if err != nil {
		return err
	}
	if n != len(line) {
		return io.ErrShortWrite
	}
	return nil
}
