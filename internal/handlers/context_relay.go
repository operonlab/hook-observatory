package handlers

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/joneshong/hook-observatory/internal/core"
)

func init() {
	entry := core.Entry{
		Handler:    contextRelayHandle,
		ModuleName: "sessionflow",
	}
	core.Register("SessionStart", entry)
	core.Register("PreCompact", entry)
}

// crHandoffMaxAge bounds automatic delivery, not the payload's life. A handoff
// older than this is skipped but left on disk / in the channel, so it can still
// be recovered by hand; only the next /handoff write replaces it. Both the redis
// and the file path apply it, so the two sources age out identically.
const crHandoffMaxAge = 7 * 24 * time.Hour

// crHandoffDir is a var so tests can point it at a temp dir.
var crHandoffDir = "/tmp/handoff"

// crReadRedis indirects the session-channel read so the file fallback can be
// exercised without a live channel.
var crReadRedis = crReadFromRedis

var crPaneRe = regexp.MustCompile(`^pane-\d+$`)

func crBaseURL() string {
	return core.Cfg().GetService("session_channel_url")
}

// crLocalKey delegates rather than repeating the lookup. Its own copy used to
// fall back to the public default credential when SESSION_CHANNEL_KEY was
// unset — which on this machine it always was — so every SessionStart and
// PreCompact relay authenticated with a string anyone could read out of the
// binary.
func crLocalKey() string {
	return sessionChannelLocalKeyValue()
}

func crPaneID() string {
	pane := os.Getenv("TMUX_PANE")
	if pane == "" {
		return ""
	}
	pid := strings.ReplaceAll(pane, "%", "pane-")
	if crPaneRe.MatchString(pid) {
		return pid
	}
	return ""
}

func crPaneNum() string {
	pane := os.Getenv("TMUX_PANE")
	if pane == "" {
		return ""
	}
	num := strings.ReplaceAll(pane, "%", "")
	for _, c := range num {
		if c < '0' || c > '9' {
			return ""
		}
	}
	return num
}

// ---------------------------------------------------------------------------
// Main handler
// ---------------------------------------------------------------------------

func contextRelayHandle(eventType, _ string, _ map[string]any, _ string) core.HookResult {
	switch eventType {
	case "SessionStart":
		return crSessionStart()
	case "PreCompact":
		return core.Notice{
			Tag:    "context-relay",
			Level:  core.LevelInfo,
			Head:   "Context 即將壓縮",
			Detail: "要完整交棒到新 session 的話",
			Action: "handoff spawn",
		}.Result()
	}
	return core.Allow()
}

func crSessionStart() core.HookResult {
	pane := crPaneID()
	paneNum := crPaneNum()
	if pane == "" || paneNum == "" {
		return core.Allow()
	}

	// Priority 1: Redis via session-channel
	redisMsg := crReadRedis(pane)
	if redisMsg != nil {
		text, _ := redisMsg["text"].(string)
		tag, _ := redisMsg["tag"].(string)
		srcTS := crSourceTimestamp(redisMsg)
		if text != "" && tag != "consumed" && text != "__consumed__" && !crStale(srcTS) {
			n := crRecordDelivery(paneNum, text, srcTS)
			return core.Message(crRepeatPrefix(n) + text)
		}
	}

	// Priority 2: file fallback
	fileData := crReadFromFile(paneNum)
	if fileData != nil {
		handoffMD, _ := fileData["handoff_md"].(string)
		sourcePane, _ := fileData["source_pane"].(string)
		if sourcePane == "" {
			sourcePane = "?"
		}
		ts := fmt.Sprintf("%v", fileData["timestamp"])
		role, _ := fileData["role"].(string)
		srcTS := crSourceTimestamp(fileData)
		if handoffMD != "" && !crStale(srcTS) {
			// Key off the raw markdown, not the formatted body — the body embeds a
			// relative age that shifts every read, which would make each redelivery
			// look like a fresh payload.
			n := crRecordDelivery(paneNum, handoffMD, srcTS)
			return core.Message(crRepeatPrefix(n) + crFormatHandoff(handoffMD, sourcePane, ts, role))
		}
	}

	return core.Allow()
}

// ---------------------------------------------------------------------------
// Redis via HTTP
// ---------------------------------------------------------------------------

func crReadFromRedis(pane string) map[string]any {
	base := crBaseURL()
	if base == "" {
		return nil
	}
	topic := "handoff:" + pane
	url := fmt.Sprintf("%s/api/messages/%s?count=50", base, topic)
	req, err := http.NewRequest("GET", url, nil)
	if err != nil {
		return nil
	}
	req.Header.Set("x-local-key", crLocalKey())
	client := &http.Client{Timeout: 5 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return nil
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil
	}
	var data map[string]any
	if err := json.Unmarshal(body, &data); err != nil {
		return nil
	}
	msgs, _ := data["messages"].([]any)
	if len(msgs) == 0 {
		return nil
	}
	// xrange oldest-first → take last
	last, ok := msgs[len(msgs)-1].(map[string]any)
	if !ok {
		return nil
	}
	return last
}

// ---------------------------------------------------------------------------
// File fallback
// ---------------------------------------------------------------------------

func crReadFromFile(paneNum string) map[string]any {
	if paneNum == "" {
		return nil
	}
	for _, c := range paneNum {
		if c < '0' || c > '9' {
			return nil
		}
	}
	path := filepath.Join(crHandoffDir, paneNum+".json")
	data, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var out map[string]any
	if err := json.Unmarshal(data, &out); err != nil {
		return nil
	}
	return out
}

// ---------------------------------------------------------------------------
// Delivery ledger
// ---------------------------------------------------------------------------
//
// The delivery record lives apart from the payload: reading a handoff no longer
// destroys it, so a delivery that never reaches anyone can be read again. Nothing
// in this file removes a payload — the next /handoff write replaces it, and age
// (crHandoffMaxAge) only stops automatic delivery, it never deletes.

func crDeliveryLedgerPath(paneNum string) string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".claude", "data", "handoff-delivered", paneNum+".log")
}

// crRecordDelivery appends one delivery line and returns how many times this
// same payload has now been handed over (1 = first). Every failure path returns
// a usable count instead of an error — a broken ledger must never withhold a
// handoff.
//
// ponytail: unbounded append, one full read per SessionStart. Rotate to the last
// K lines once a pane's ledger grows past a few thousand lines.
func crRecordDelivery(paneNum, payload, srcTS string) int {
	path := crDeliveryLedgerPath(paneNum)
	if path == "" || paneNum == "" {
		return 1
	}
	key := crPayloadKey(payload)
	count := 1
	if data, err := os.ReadFile(path); err == nil {
		for _, line := range strings.Split(string(data), "\n") {
			if strings.HasPrefix(line, key+"\t") {
				count++
			}
		}
	}
	if srcTS == "" {
		srcTS = "-"
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return count
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return count
	}
	defer f.Close()
	_, _ = fmt.Fprintf(f, "%s\t%s\n", key, srcTS)
	return count
}

func crPayloadKey(payload string) string {
	sum := sha256.Sum256([]byte(payload))
	return hex.EncodeToString(sum[:])[:16]
}

// crSourceTimestamp pulls the payload's own timestamp so the ledger records when
// the handoff was written, not when it was read.
func crSourceTimestamp(m map[string]any) string {
	for _, k := range []string{"timestamp", "ts"} {
		switch v := m[k].(type) {
		case string:
			if v != "" {
				return v
			}
		case float64:
			return strconv.FormatFloat(v, 'f', -1, 64)
		}
	}
	return ""
}

// crStale reports whether a payload is too old to hand over unasked. An
// unparseable or absent timestamp is not staleness: an unknown age must never
// silence a handoff, so those are delivered.
func crStale(srcTS string) bool {
	if srcTS == "" {
		return false
	}
	if epoch, err := strconv.ParseFloat(srcTS, 64); err == nil {
		if epoch <= 0 {
			return false
		}
		return time.Since(time.Unix(int64(epoch), 0)) > crHandoffMaxAge
	}
	if t, err := time.Parse(time.RFC3339, srcTS); err == nil {
		return time.Since(t) > crHandoffMaxAge
	}
	return false
}

func crRepeatPrefix(n int) string {
	if n <= 1 {
		return ""
	}
	return fmt.Sprintf("⚠️ 這是第 %d 次交付此 handoff（內容尚未被新的 handoff 取代）\n\n", n)
}

// ---------------------------------------------------------------------------
// Format
// ---------------------------------------------------------------------------

func crFormatHandoff(handoffMD, source, tsStr string, role string) string {
	age := ""
	if ts, err := parseFloat(tsStr); err == nil && ts > 0 {
		delta := int(time.Since(time.Unix(int64(ts), 0)).Seconds())
		switch {
		case delta < 60:
			age = fmt.Sprintf("%d 秒前", delta)
		case delta < 3600:
			age = fmt.Sprintf("%d 分鐘前", delta/60)
		default:
			age = fmt.Sprintf("%d 小時前", delta/3600)
		}
	}
	header := fmt.Sprintf("[Context Relay] 接續自 %s 的工作", source)
	if age != "" {
		header += fmt.Sprintf("(%s)", age)
	}
	if role != "" {
		header += fmt.Sprintf("\n**角色**: %s", role)
	}
	return fmt.Sprintf("%s\n\n%s", header, handoffMD)
}

func parseFloat(s string) (float64, error) {
	var f float64
	_, err := fmt.Sscanf(s, "%f", &f)
	return f, err
}
