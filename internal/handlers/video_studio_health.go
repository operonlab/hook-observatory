package handlers

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/joneshong/hook-observatory/internal/core"
)

func init() {
	core.Register("SessionStart", core.Entry{Matcher: "", Handler: videoStudioHealthHandle, Critical: false, ModuleName: "maintenance"})
}

func videoStudioHealthHandle(_, _ string, _ map[string]any, _ string) core.HookResult {
	home, err := os.UserHomeDir()
	if err != nil {
		return videoStudioReport("無法取得 HOME", 2, true, true)
	}
	return videoStudioHealthAt(home, true)
}

// videoStudioHealthAt separates "studio is not deployed on this machine"
// (silent) from "studio is here but its checker is gone" (cannot tell, and
// says so) — folding the second into the first would retire the check the
// day someone moves the script.
func videoStudioHealthAt(home string, withDelta bool) core.HookResult {
	studio := filepath.Join(home, "workshop/studio/video")
	if _, err := os.Stat(studio); os.IsNotExist(err) {
		return core.Allow()
	}
	script := filepath.Join(studio, "tools/studio_check.py")
	if _, err := os.Stat(script); err != nil {
		return videoStudioReport("studio 在但檢查工具不在："+script, 2, true, withDelta)
	}
	result := core.RunCmd([]string{filepath.Join(home, ".local/bin/python3"), script, "--json"}, "", 3*time.Second, "")
	if result == nil {
		return videoStudioReport("執行失敗", 2, true, withDelta)
	}
	if result.TimedOut {
		return videoStudioReport("逾時", result.ExitCode, true, withDelta)
	}
	return videoStudioReport(result.Stdout, result.ExitCode, false, withDelta)
}

type videoStudioIssue struct {
	File   string `json:"file"`
	Line   int    `json:"line"`
	Path   string `json:"path"`
	Reason string `json:"reason"`
}

type videoStudioJSON struct {
	Status       string             `json:"status"`
	Reason       string             `json:"reason"`
	Unregistered []string           `json:"unregistered"`
	Broken       []videoStudioIssue `json:"broken"`
	Invalid      []videoStudioIssue `json:"invalid"`
}

func videoStudioReport(stdout string, exitCode int, runErr bool, withDelta bool) core.HookResult {
	unknown := func(reason string) core.HookResult {
		if reason == "" {
			reason = "執行失敗"
		}
		notice := core.Notice{Tag: "video-studio-unknown", Level: core.LevelInfo, Head: "影片 studio 檢查跑不完", Detail: reason}
		if withDelta {
			// The same "cannot finish" every session is wallpaper unless it
			// says whether it is new.
			notice.Delta = core.NoticeDelta("video-studio-unknown", "", "", 1)
		}
		return notice.Result()
	}
	if runErr {
		return unknown(stdout)
	}
	var report videoStudioJSON
	if err := json.Unmarshal([]byte(stdout), &report); err != nil {
		return unknown(fmt.Sprintf("JSON 解析失敗：%v", err))
	}
	if report.Status == "unknown" {
		return unknown(report.Reason)
	}
	if report.Status == "pass" && exitCode == 0 {
		return core.Allow()
	}
	if report.Status != "fail" || exitCode != 1 {
		return unknown(fmt.Sprintf("狀態與 exit code 不一致：%s / %d", report.Status, exitCode))
	}
	n, m, k := len(report.Unregistered), len(report.Broken), len(report.Invalid)
	clauses := []string{}
	if n > 0 {
		clauses = append(clauses, fmt.Sprintf("%d 處未登記", n))
	}
	if m > 0 {
		clauses = append(clauses, fmt.Sprintf("%d 處斷鏈", m))
	}
	if k > 0 {
		clauses = append(clauses, fmt.Sprintf("%d 處格式錯", k))
	}
	if len(clauses) == 0 {
		return unknown("fail 狀態沒有缺陷")
	}
	lines := []string{}
	for _, item := range report.Unregistered {
		if len(lines) == 5 {
			break
		}
		lines = append(lines, filepath.Base(item))
	}
	for _, item := range report.Broken {
		if len(lines) == 5 {
			break
		}
		lines = append(lines, fmt.Sprintf("%s:%d → %s", item.File, item.Line, item.Path))
	}
	for _, item := range report.Invalid {
		if len(lines) == 5 {
			break
		}
		lines = append(lines, fmt.Sprintf("%s：%s", item.File, item.Reason))
	}
	notice := core.Notice{Tag: "video-studio", Level: core.LevelAlert,
		Head: "影片 studio 有 " + strings.Join(clauses, "、"), Detail: strings.Join(lines, "\n"),
		Action: "~/.local/bin/python3 ~/workshop/studio/video/tools/studio_check.py"}
	if withDelta {
		notice.Delta = core.NoticeDelta("video-studio", "", "", n+m+k)
	}
	return notice.Result()
}
