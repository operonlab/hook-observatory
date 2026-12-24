package voicenotify

import (
	"bufio"
	"bytes"
	"encoding/base64"
	"encoding/json"
	"io"
	"math"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/joneshong/hook-observatory/internal/textutil"
)

// QueueEntry mirrors the JSON line written to /tmp/claude-tts-queue.jsonl.
type QueueEntry struct {
	Text  string `json:"text"`
	Voice string `json:"voice"`
	Rate  string `json:"rate"`
	Vol   string `json:"vol"`
}

// Play synthesises and plays a single TTS entry.
//
// Three-layer fallback with stations/tts as the primary entry point:
//
//  1. stations/tts `/synthesize`     — default engine=edge (zh-CN-YunjianNeural)
//  2. edge-tts CLI (local fallback)  — used only if the station is down
//  3. macOS `say` → afplay           — last resort if edge-tts CLI missing
//
// The station wraps edge-tts internally (stations/tts/engines/edge.py), so
// Go stays thin: one HTTP call, parse `{audio_path}`, afplay locally.
// Operators switch engines centrally via CLAUDE_TTS_ENGINE (default "edge")
// or CLAUDE_TTS_VOICE — the Go binary doesn't need to know anything about
// the engine catalogue.
func Play(e QueueEntry) {
	vol := e.Vol
	if vol == "" {
		vol = "0.3"
	}

	// Each tier is a different voice, so log which one spoke: when the station's
	// engine broke (edge-tts 403, 2026-10-12) the only symptom was a changed voice.
	said := textutil.ClipBytes(e.Text, 120)

	// 1) Workshop stations/tts (default: edge engine)
	why := playStation(e.Text, vol)
	if why == "" {
		debugLog("Play", "", "tier_station", "", said)
		return
	}

	// 2) Local edge-tts CLI fallback (used when the station is unreachable)
	voice := e.Voice
	if voice == "" {
		voice = Voice
	}
	rate := e.Rate
	if rate == "" {
		rate = Rate
	}
	if playEdgeTTS(e.Text, voice, rate, vol) {
		debugLog("Play", "", "tier_edge_cli", "station: "+why, said)
		return
	}

	// 3) macOS `say` — truly offline fallback
	tried := "station: " + why + "; edge-tts CLI wrote no audio"
	if playSay(e.Text, vol) {
		debugLog("Play", "", "tier_say", tried, said)
		return
	}
	debugLog("Play", "", "no_audio", tried+"; say wrote no audio", said)
}

// playEdgeTTS runs `edge-tts --voice ... --rate ... --text ... --write-media
// /tmp/claude-tts-play.mp3` then afplay. Returns true on success.
func playEdgeTTS(text, voice, rate, vol string) bool {
	if !which("edge-tts") {
		return false
	}
	tmp := "/tmp/claude-tts-play.mp3"
	_ = os.Remove(tmp)
	runCmd(15*time.Second, "edge-tts", "--voice", voice, "--rate", rate, "--text", text, "--write-media", tmp)
	info, err := os.Stat(tmp)
	if err != nil || info.Size() == 0 {
		return false
	}
	playFile(tmp, vol)
	pushToWebui(tmp, text)
	return true
}

// playStation calls stations/tts `/synthesize` and afplay the returned
// audio_path. Honours CLAUDE_TTS_ENGINE / CLAUDE_TTS_VOICE env vars.
// Returns "" once played, otherwise why the station gave no audio.
func playStation(text, vol string) string {
	audioPath, why := playViaService(text)
	if why != "" {
		return why
	}
	playFile(audioPath, vol)
	pushToWebui(audioPath, text)
	return ""
}

// playSay is the last-resort `say -v Meijia` → afplay path. macOS-only.
// Returns true once played.
func playSay(text, vol string) bool {
	if !which("say") {
		return false
	}
	tmp := "/tmp/claude-tts-play.aiff"
	_ = os.Remove(tmp)
	runCmd(15*time.Second, "say", "-v", "Meijia", "-r", "320", "-o", tmp, text)
	info, err := os.Stat(tmp)
	if err != nil || info.Size() == 0 {
		return false
	}
	playFile(tmp, vol)
	pushToWebui(tmp, text)
	return true
}

// playViaService POSTs /synthesize?text=...&voice=...&speed=...&engine=...
// and returns (audio_path, "") on success, or ("", why) on any failure so the
// caller can log it and fall through to edge-tts / say. Every reason passes
// through redact here, whichever branch produced it.
func playViaService(text string) (string, string) {
	path, why := requestStation(text)
	return path, redact(why)
}

// credentialParam matches the query values edge-tts authenticates with
// (TrustedClientToken, Ocp-Apim-Subscription-Key), in any case and any
// surrounding error format; the station's tracebacks quote those URLs.
var credentialParam = regexp.MustCompile(`(?i)((?:token|key)=)[^&'"\s\\]+`)

func redact(s string) string {
	return credentialParam.ReplaceAllString(s, "${1}…")
}

func requestStation(text string) (string, string) {
	if strings.TrimSpace(text) == "" {
		return "", "empty text"
	}

	// Rate strings ("+20%", "-10%") are an edge-tts convention; stations/tts
	// takes `speed` as a float multiplier. Convert when recognisable.
	speed := rateToSpeed(Rate)

	q := url.Values{}
	q.Set("text", text)
	q.Set("voice", TTSVoice)
	q.Set("speed", strconv.FormatFloat(speed, 'f', 3, 64))
	q.Set("engine", TTSEngine)
	q.Set("format", "wav")

	endpoint := TTSURL
	if strings.Contains(endpoint, "?") {
		endpoint += "&" + q.Encode()
	} else {
		endpoint += "?" + q.Encode()
	}

	req, err := http.NewRequest(http.MethodPost, endpoint, nil)
	if err != nil {
		return "", "request: " + err.Error()
	}
	client := &http.Client{Timeout: 30 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return "", "unreachable: " + err.Error()
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
		return "", statusReason(resp.StatusCode, body)
	}
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return "", "read body: " + err.Error()
	}
	var parsed struct {
		AudioPath string `json:"audio_path"`
		Error     string `json:"error"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return "", "bad json: " + err.Error()
	}
	if parsed.Error != "" {
		return "", "station error: " + textutil.ClipBytes(parsed.Error, 160)
	}
	if parsed.AudioPath == "" {
		return "", "no audio_path"
	}
	if _, err := os.Stat(parsed.AudioPath); err != nil {
		return "", "audio_path missing: " + parsed.AudioPath
	}
	return parsed.AudioPath, ""
}

// statusReason keeps the end of an error body, where the station's traceback
// names the failure, and drops the URL that follows it: edge-tts puts its
// client token in that URL.
func statusReason(code int, body []byte) string {
	s := string(body)
	if i := strings.LastIndex(s, ", url="); i >= 0 {
		s = s[:i]
	}
	return "HTTP " + strconv.Itoa(code) + ": " + textutil.TailBytes(strings.TrimSpace(s), 160)
}

// rateToSpeed maps edge-tts rate strings ("+20%", "-10%") onto the float
// speed multiplier stations/tts expects. Unrecognised formats default to 1.0.
func rateToSpeed(rate string) float64 {
	s := strings.TrimSpace(rate)
	if s == "" {
		return 1.0
	}
	neg := false
	if strings.HasPrefix(s, "+") {
		s = s[1:]
	} else if strings.HasPrefix(s, "-") {
		neg = true
		s = s[1:]
	}
	s = strings.TrimSuffix(s, "%")
	v, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return 1.0
	}
	if neg {
		return 1.0 - v/100.0
	}
	return 1.0 + v/100.0
}

func pushToWebui(path, text string) {
	data, err := os.ReadFile(path)
	if err != nil {
		return
	}
	b64 := base64.StdEncoding.EncodeToString(data)
	payload, err := json.Marshal(map[string]any{"audio": b64, "text": text})
	if err != nil {
		return
	}
	req, err := http.NewRequest(http.MethodPost, strings.TrimRight(WebuiURL, "/")+"/api/tts/push", bytes.NewReader(payload))
	if err != nil {
		return
	}
	req.Header.Set("Content-Type", "application/json")
	client := &http.Client{Timeout: 3 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return
	}
	_ = resp.Body.Close()
}

// arkLeadIn is prepended silence so SoundSource's ARK attaches its per-process
// muter before speech starts. ARK taps each new process ~0.45–0.53s after its
// audio IO starts (measured in coreaudiod log, keyed off IO start, not signal),
// and every afplay is a new process, so without it the opening plays at the
// device's full volume.
const arkLeadIn = "0.8"

// playerSocket is the resident "Claude Voice" player (voice-player/). SoundSource
// keeps a long-lived process tapped once it has a setting for it, so playing
// through it neither leaks the opening at the raw device level nor needs
// arkLeadIn — and it gets its own volume/mute row in SoundSource.
var playerSocket = "/tmp/claude-voice-player.sock"

// playViaPlayer hands path to the resident player and waits until it has
// finished playing. The player acks "playing" once playback has started, so
// false means this file was definitely not played (unreachable, refused, or
// gone before starting) and the caller can fall back without double-playing.
func playViaPlayer(path, vol string) bool {
	v, err := strconv.ParseFloat(vol, 64)
	if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
		v = 0.3
	}
	req, err := json.Marshal(map[string]any{"path": path, "vol": v})
	if err != nil {
		debugLog("Play", "", "player_bad_request", err.Error(), path)
		return false
	}
	conn, err := net.DialTimeout("unix", playerSocket, time.Second)
	if err != nil {
		return false
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	if _, err := conn.Write(append(req, '\n')); err != nil {
		return false
	}
	r := bufio.NewReader(conn)
	ack, err := r.ReadString('\n')
	if ack = strings.TrimSpace(ack); err != nil || ack != "playing" {
		debugLog("Play", "", "player_not_started", ack, path)
		return false
	}
	_ = conn.SetDeadline(time.Now().Add(120 * time.Second))
	done, err := r.ReadString('\n')
	if done = strings.TrimSpace(done); err != nil || done != "ok" {
		debugLog("Play", "", "player_error_after_start", done, path)
	}
	return true
}

// playFile plays path through the resident player, falling back to afplay
// prefixed with arkLeadIn of silence. If sox can't pad, it plays the original
// unpadded. Each fallback step is logged so a degraded path is visible.
func playFile(path, vol string) {
	if playViaPlayer(path, vol) {
		return
	}
	debugLog("Play", "", "fallback_afplay", playerSocket, path)
	padded := "/tmp/claude-tts-padded.wav"
	_ = os.Remove(padded)
	runCmd(10*time.Second, "sox", path, padded, "pad", arkLeadIn, "0")
	if info, err := os.Stat(padded); err != nil || info.Size() == 0 {
		debugLog("Play", "", "pad_failed", path, "")
		padded = path
	}
	runCmd(30*time.Second, "afplay", "-v", vol, padded)
}

// runCmd runs a command with a timeout, discarding stdout/stderr. Errors are
// silent — TTS never blocks or crashes the hook.
func runCmd(timeout time.Duration, name string, args ...string) {
	cmd := exec.Command(name, args...)
	cmd.Stdout = nil
	cmd.Stderr = nil
	if err := cmd.Start(); err != nil {
		return
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case <-time.After(timeout):
		_ = cmd.Process.Kill()
		<-done
	case <-done:
	}
}

func which(name string) bool {
	_, err := exec.LookPath(name)
	return err == nil
}

// parseFloatOr is kept for back-compat with any remaining callers that parse
// the vol string. Uses strconv directly now that we import it for rateToSpeed.
func parseFloatOr(s string, fallback float64) float64 {
	if v, err := strconv.ParseFloat(s, 64); err == nil {
		return v
	}
	return fallback
}
