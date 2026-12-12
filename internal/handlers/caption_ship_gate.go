package handlers

// Caption ship gate: owner corrected unsegmented subtitles on 2026-11-24 and
// 2026-12-07 despite the documented rule; both videos lacked subtitle sidecars.
// Outcomes: pass or declared caption-less, block a failed check, or block once
// then warn when the checker itself breaks. WORKSHOP_DISABLE_CAPTIONGATE=1 disables it.

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/joneshong/hook-observatory/internal/core"
	"github.com/joneshong/hook-observatory/internal/textutil"
)

func init() {
	for _, name := range []string{"SendUserFile", "Bash"} {
		core.Register("PreToolUse", core.Entry{Matcher: name, Handler: captionShipHandle, Critical: true, ModuleName: "caption_ship"})
	}
}

// Only a command that starts with a read-only tool is a probe. deckcast's
// dsProbeRe matches grep anywhere, which would let `gbs_run.py upload v.mp4 | grep id`
// through unchecked.
var captionProbeRe = regexp.MustCompile(`^\s*(?:grep|rg|ag|cat|less|head|tail|sed|awk)\b|--help\b`)

var captionUploadRe = regexp.MustCompile(`(?:^|[;&|]\s*|\s)(?:\S*/)?(?:gbs_run\.py\s+upload|yt_upload\.py)\s+("[^"]+"|'[^']+'|\S+)`)
var captionAttachRe = regexp.MustCompile(`(?:^|\s)(?:\S*/)?yt_captions\.py\s+\S+[^;&|]*`)
var captionLangRe = regexp.MustCompile(`(?:^|\s)lang=("[^"]+"|'[^']+'|\S+)`)

func captionShipHandle(_, toolName string, input map[string]any, raw string) core.HookResult {
	if os.Getenv("WORKSHOP_DISABLE_CAPTIONGATE") == "1" {
		return core.Allow()
	}
	var payload struct {
		Cwd string `json:"cwd"`
	}
	_ = json.Unmarshal([]byte(raw), &payload)
	cwd := payload.Cwd
	var videos, captions []string
	switch toolName {
	case "SendUserFile":
		switch files := input["files"].(type) {
		case []string:
			videos = append(videos, files...)
		case []any:
			for _, f := range files {
				if s, ok := f.(string); ok {
					videos = append(videos, s)
				}
			}
		}
	case "Bash":
		cmd, _ := input["command"].(string)
		if captionProbeRe.MatchString(cmd) {
			return core.Allow()
		}
		cwd = dsCwd(cmd, raw)
		for _, m := range captionUploadRe.FindAllStringSubmatch(cmd, -1) {
			videos = append(videos, strings.Trim(m[1], `"'`))
		}
		for _, attach := range captionAttachRe.FindAllString(cmd, -1) {
			for _, m := range captionLangRe.FindAllStringSubmatch(attach, -1) {
				p := strings.Trim(m[1], `"'`)
				if strings.EqualFold(filepath.Ext(p), ".srt") {
					captions = append(captions, captionPath(p, cwd))
				}
			}
		}
	default:
		return core.Allow()
	}
	var blocks, notices []string
	for _, p := range videos {
		if !captionVideo(p) {
			continue
		}
		p = captionPath(p, cwd)
		if _, err := os.Stat(p); err != nil {
			continue
		}
		result := captionCheckVideo(p)
		if result.IsBlock() {
			blocks = append(blocks, filepath.Base(p)+": "+result.Reason)
		} else if result.Message != "" {
			notices = append(notices, result.Message)
		}
	}
	if len(captions) > 0 {
		result := captionRun(captions)
		if result.IsBlock() {
			blocks = append(blocks, "yt_captions.py: "+result.Reason)
		} else if result.Message != "" {
			notices = append(notices, result.Message)
		}
	}
	if len(blocks) > 0 {
		return core.Block(strings.Join(blocks, "\n"))
	}
	if len(notices) > 0 {
		return core.Message(strings.Join(notices, "\n"))
	}
	return core.Allow()
}

func captionPath(p, cwd string) string {
	if filepath.IsAbs(p) {
		return p
	}
	return filepath.Join(cwd, p)
}
func captionVideo(p string) bool {
	switch strings.ToLower(filepath.Ext(p)) {
	case ".mp4", ".mov", ".m4v", ".webm", ".mkv":
		return true
	}
	return false
}
func captionCheckVideo(video string) core.HookResult {
	stem := strings.TrimSuffix(filepath.Base(video), filepath.Ext(video))
	dir := filepath.Dir(video)
	declaration := filepath.Join(dir, stem+".nocaptions")
	if data, err := os.ReadFile(declaration); err == nil && strings.TrimSpace(string(data)) != "" {
		first := strings.SplitN(strings.TrimSpace(string(data)), "\n", 2)[0]
		return core.Message("caption gate: " + filepath.Base(video) + " declared no captions: " + first)
	}
	var sidecars []string
	for _, p := range []string{filepath.Join(dir, stem+".srt"), filepath.Join(dir, stem+".subs.json")} {
		if fi, err := os.Stat(p); err == nil && !fi.IsDir() {
			sidecars = append(sidecars, p)
		}
	}
	matches, _ := filepath.Glob(filepath.Join(dir, stem+".*.srt"))
	sidecars = append(sidecars, matches...)
	if len(sidecars) == 0 {
		return core.Block(fmt.Sprintf("這支片旁邊沒有字幕檔，出片閘擋下（owner 規則：字幕一律分段）。有字幕：把 cue 匯出成 %s.srt 或 %s.subs.json 放在影片旁再送；沒字幕：寫 %s.nocaptions，一行說明原因。", stem, stem, stem))
	}
	return captionRun(sidecars)
}
func captionRun(paths []string) core.HookResult {
	checker := os.Getenv("WORKSHOP_CAPTION_CHECKER")
	if checker == "" {
		home, _ := os.UserHomeDir()
		checker = filepath.Join(home, "workshop/studio/video/shared/qa/caption_check.py")
	}
	python := os.Getenv("WORKSHOP_CAPTION_PYTHON")
	if python == "" {
		home, _ := os.UserHomeDir()
		python = filepath.Join(home, ".local/bin/python3")
	}
	if _, err := os.Stat(checker); err != nil {
		return captionBroken("checker missing: " + err.Error())
	}
	args := append([]string{python, checker}, paths...)
	result := core.RunCmd(args, "", 8*time.Second, "")
	if result == nil {
		return captionBroken("checker could not start")
	}
	if result.TimedOut {
		return captionBroken("checker timed out")
	}
	output := textutil.ClipBytes(strings.TrimSpace(result.Stdout+"\n"+result.Stderr), 1500)
	switch result.ExitCode {
	case 0:
		return core.Message("caption gate: checked " + strings.Join(paths, ", "))
	case 1:
		return core.Block("caption gate: 字幕分段未通過：" + output + "\n請拆成逐子句 cue 後重試。")
	case 2:
		return core.Block("caption gate: could not check: " + output)
	default:
		return captionBroken(fmt.Sprintf("checker exited %d: %s", result.ExitCode, output))
	}
}
func captionBroken(reason string) core.HookResult {
	home, _ := os.UserHomeDir()
	sid := core.ClaudeSessionID()
	if sid == "" {
		sid = "unknown"
	}
	marker := filepath.Join(home, ".hook-observatory/markers", ".caption-ship-degraded-"+sid)
	msg := "caption gate itself broken: " + reason + "; subtitles have not been checked"
	if _, err := os.Stat(marker); err == nil {
		// the agent shipping the video is the one who must know it went unchecked
		return core.MessageToModel(msg)
	}
	if err := os.MkdirAll(filepath.Dir(marker), 0o755); err == nil {
		_ = os.WriteFile(marker, []byte(reason), 0o644)
	}
	return core.Block(msg + " (first failure this session)")
}
