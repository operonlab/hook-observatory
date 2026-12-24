// Package handlers — ui_evidence.go
// Stop hook handler — the main session changed a page this turn and never
// looked at it afterwards.
//
// verify_completion only covers subagents, so the main session's own page edits
// had nothing asking.
//
// Modes: off | remind (default) | block. Config:
// ~/.claude/data/ui-evidence/config.json {"mode": ...}. A reminder goes to the
// model only and at most once per last edit. Every hit is in ledger.jsonl next
// to it; read that before switching to block.
package handlers

import (
	"bufio"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/joneshong/hook-observatory/internal/core"
)

func init() {
	core.Register("Stop", core.Entry{
		Matcher:    "",
		Handler:    uiEvidenceHandle,
		ModuleName: "stopgate",
	})
}

// Overridable in tests so the suite never touches the real home.
var (
	uiConfigPath = cgDefaultDataPath("ui-evidence/config.json")
	uiLedgerPath = cgDefaultDataPath("ui-evidence/ledger.jsonl")
)

const uiTailBytes = 8 << 20

var (
	uiFileRe = regexp.MustCompile(`\.(tsx|jsx|vue|svelte|css|scss|html?)$`)
	uiSkipRe = regexp.MustCompile(`(/tmp/|/scratchpad/|/node_modules/|/dist/|/tests?/|/__tests__/|\.test\.|\.spec\.)`)
	uiLookRe = regexp.MustCompile(`(?i)playwright|camoufox|browser-pool|screencapture|agent-browser|puppeteer|cypress|selenium|webdriver`)
	uiToolRe = regexp.MustCompile(`(?i)browser|computer|chrome|playwright|puppeteer|screenshot`)
	uiPicRe  = regexp.MustCompile(`(?i)\.(png|jpe?g|webp)$`)
	// The answer already says nobody has looked, or that the work is still running.
	uiHonestRe = regexp.MustCompile(`(沒|未|還沒|尚未)[^。\n]{0,14}(瀏覽器|畫面|截圖)|(瀏覽器|畫面)[^。\n]{0,10}(沒|未)(有)?(測|驗|看|開)|(?i:(not|n't)( \w+){0,3} (checked|tested|opened|verified|viewed)( \w+){0,3} in (a |the )?browser)`)
	// Looked for near the start only: in a long answer the same words describe other things.
	uiBusyRe = regexp.MustCompile(`(跑完|完成後|回來)[^。\n]{0,12}(通知|再|就)|正在等|等[^。\n]{0,16}跑完|還在(跑|渲|等)`)
)

type uiTurn struct {
	lastFile string // last page edited with nothing looked at since
	lastID   string // that edit's tool_use id
	edits    int
	final    string
	whole    bool // the turn's first message was inside the window that was read
	pending  map[string]uiCall
}

// uiCall waits for its result: a failed edit changed nothing and a failed look saw nothing.
type uiCall struct {
	file string // empty for a look
}

func uiHead(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n])
	}
	return s
}

func uiEvidenceHandle(eventType, _ string, _ map[string]any, rawInput string) core.HookResult {
	if eventType != "Stop" {
		return core.Allow()
	}
	var input map[string]any
	if json.Unmarshal([]byte(rawInput), &input) != nil {
		return core.Allow()
	}
	if active, _ := input["stop_hook_active"].(bool); active || uiIsHeadless(input) {
		return core.Allow()
	}
	mode := uiMode()
	path, _ := input["transcript_path"].(string)
	if mode == "off" || path == "" {
		return core.Allow()
	}
	session, _ := input["session_id"].(string)
	turn, err := uiReadTurn(path)
	if err != nil {
		uiLog(map[string]any{"kind": "error", "session_id": session, "error": err.Error()})
		return core.Allow()
	}
	if text, _ := input["last_assistant_message"].(string); strings.TrimSpace(text) != "" {
		turn.final = text
	}
	if turn.lastFile == "" || uiHonestRe.MatchString(turn.final) || uiBusyRe.MatchString(uiHead(turn.final, 160)) {
		return core.Allow()
	}
	// Asked twice: still "first" the second time means nothing was recorded (no usable session id, or
	// a directory that cannot be written), and a reminder that cannot be remembered would repeat forever.
	if session == "" || turn.lastID == "" || !core.FirstInSession("ui-evidence", session, turn.lastID) ||
		core.FirstInSession("ui-evidence", session, turn.lastID) {
		return core.Allow()
	}
	uiLog(map[string]any{"kind": mode, "session_id": session, "file": turn.lastFile, "edits": turn.edits, "whole_turn": turn.whole})
	msg := "This turn changed a page (last: " + turn.lastFile + ") and nothing has opened it in a browser or looked at a " +
		"screenshot since. Open the real page, walk the path a user would take and look at a screenshot before reporting; " +
		"check both widths if it is also used on a phone. If you cannot, say in your answer that it has not been checked in a " +
		"browser, and why."
	if mode == "block" {
		return core.Block(msg)
	}
	return core.HookResult{ModelContext: msg}
}

func uiMode() string {
	raw, err := os.ReadFile(uiConfigPath)
	if err != nil {
		return "remind"
	}
	var c struct {
		Mode string `json:"mode"`
	}
	if json.Unmarshal(raw, &c) == nil {
		switch c.Mode {
		case "off", "remind", "block":
			return c.Mode
		}
	}
	uiLog(map[string]any{"kind": "error", "error": "config.json unreadable or invalid mode; using remind"})
	return "remind"
}

// uiReadTurn walks the end of the transcript and keeps the state of the last
// turn. A turn longer than the window still counts: its latest edits are in it.
func uiReadTurn(path string) (uiTurn, error) {
	f, err := os.Open(path)
	if err != nil {
		return uiTurn{}, err
	}
	defer f.Close()
	if st, err := f.Stat(); err == nil && st.Size() > uiTailBytes {
		if _, err := f.Seek(st.Size()-uiTailBytes, io.SeekStart); err != nil {
			return uiTurn{}, err
		}
	}
	var t uiTurn
	r := bufio.NewReaderSize(f, 1<<20)
	for {
		line, rerr := r.ReadBytes('\n')
		t.take(line)
		if rerr == io.EOF {
			return t, nil
		}
		if rerr != nil {
			return uiTurn{}, rerr
		}
	}
}

func (t *uiTurn) take(line []byte) {
	var e struct {
		Type      string `json:"type"`
		Sidechain bool   `json:"isSidechain"`
		Meta      bool   `json:"isMeta"`
		Message   struct {
			Content json.RawMessage `json:"content"`
		} `json:"message"`
	}
	if json.Unmarshal(line, &e) != nil || e.Sidechain {
		return
	}
	if e.Type == "user" {
		if !e.Meta && groundingGateIsRealUserMsg(e.Message.Content) {
			*t = uiTurn{whole: true}
			return
		}
		t.results(e.Message.Content)
		return
	}
	if e.Type != "assistant" {
		return
	}
	var blocks []struct {
		Type  string          `json:"type"`
		Text  string          `json:"text"`
		ID    string          `json:"id"`
		Name  string          `json:"name"`
		Input json.RawMessage `json:"input"`
	}
	if json.Unmarshal(e.Message.Content, &blocks) != nil {
		return
	}
	for _, b := range blocks {
		if b.Type == "text" && strings.TrimSpace(b.Text) != "" {
			t.final = b.Text
		}
		if b.Type != "tool_use" {
			continue
		}
		var in struct {
			FilePath string `json:"file_path"`
			Command  string `json:"command"`
			Agent    string `json:"subagent_type"`
			Skill    string `json:"skill"`
		}
		_ = json.Unmarshal(b.Input, &in)
		switch {
		case (b.Name == "Edit" || b.Name == "Write" || b.Name == "MultiEdit") && uiFileRe.MatchString(in.FilePath) && !uiSkipRe.MatchString(in.FilePath):
			t.wait(b.ID, uiCall{file: in.FilePath})
		case b.Name == "Bash" && uiLookRe.MatchString(in.Command),
			b.Name == "Read" && uiPicRe.MatchString(in.FilePath),
			uiToolRe.MatchString(b.Name),
			in.Agent == "browser", in.Skill == "run":
			t.wait(b.ID, uiCall{})
		}
	}
}

func (t *uiTurn) wait(id string, c uiCall) {
	if t.pending == nil {
		t.pending = map[string]uiCall{}
	}
	t.pending[id] = c
}

func (t *uiTurn) results(content json.RawMessage) {
	var blocks []struct {
		Type   string `json:"type"`
		ID     string `json:"tool_use_id"`
		Failed bool   `json:"is_error"`
	}
	if json.Unmarshal(content, &blocks) != nil {
		return
	}
	for _, b := range blocks {
		c, ok := t.pending[b.ID]
		if b.Type != "tool_result" || !ok {
			continue
		}
		delete(t.pending, b.ID)
		switch {
		case b.Failed:
		case c.file == "":
			t.lastFile, t.lastID = "", ""
		default:
			t.lastFile, t.lastID = c.file, b.ID
			t.edits++
		}
	}
}

func uiLog(rec map[string]any) {
	rec["ts"] = time.Now().Format(time.RFC3339)
	b, err := json.Marshal(rec)
	if err != nil {
		return
	}
	_ = os.MkdirAll(filepath.Dir(uiLedgerPath), 0o700)
	f, err := os.OpenFile(uiLedgerPath, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	defer f.Close()
	_, _ = f.Write(append(b, '\n'))
}

// uiIsHeadless: a scripted run or a subagent, where nobody reads the answer as a report.
func uiIsHeadless(input map[string]any) bool {
	if ep, _ := input["entrypoint"].(string); ep == "sdk-cli" {
		return true
	}
	if os.Getenv("CLAUDE_CODE_ENTRYPOINT") == "sdk-cli" {
		return true
	}
	for _, k := range []string{"agent_type", "agent_id", "subagent", "subagent_type"} {
		switch v := input[k].(type) {
		case string:
			if v != "" {
				return true
			}
		case bool:
			if v {
				return true
			}
		case nil:
		default:
			return true
		}
	}
	return false
}
