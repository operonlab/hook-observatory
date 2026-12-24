package handlers

// deckcast_ship_gate.go — 給 `deckcast ship` 那道出片閘裝一個窄門。
//
// 為什麼要窄門：`deckcast/gates/ship.py` 本身是對的（三態、新鮮度排在所有數值
// 之前），但沒有任何東西強迫下次去跑它。按 measurement-discipline §9 的判準
// 「不跑它會怎樣？」——答案曾經是「對兩天前、90 步版的 mp4 發綠燈」，不是
// 「沒事，下次記得」。所以它需要一條強制經過的路徑。
//
// 窄門開在哪：**產出成品的那一個動作之後**。這條鏈裡唯一會生出最終 mp4 的是
// mux，所以 PostToolUse 攔到 mux 指令就把 ship 跑起來，verdict 直接推到執行者
// 眼前。攔的是「產物出現」不是「有人想起要驗」——後者正是前一版沒有的東西。
//
// verdict 一律讀 `--json-out` 的 sidecar，不解析 stdout 的句子（§9）。sidecar
// 不在＝閘根本沒跑起來，這跟「跑了但查不到」是兩件事，不可以折在一起。
//
// 三態對應：
//
//	PASS            → 一行訊息（讓「閘跑過了」本身可稽核，green 不喧嘩）
//	FAIL / UNKNOWN  → block，理由帶逐項 check 與量到的值
//	閘自己壞掉      → block，但每個 session 只擋一次，之後降級成訊息
//
// 最後那條是刻意的：一個因基礎設施缺件而永遠亮紅的閘，對下一個真問題是聾的
// （§4）。一次性擋下＋降級，等於「當場清掉或降級成已知例外」。

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/joneshong/hook-observatory/internal/core"
	"github.com/joneshong/hook-observatory/internal/textutil"
)

func init() {
	core.Register("PostToolUse", core.Entry{
		Matcher: "Bash",
		Handler: deckcastShipHandle,
		// Critical：deferrable handler 會在 5s 預算用完時被靜默跳過，而一個
		// 「有時候不跑」的閘等於沒有閘。早退的成本只有一次 regexp 比對。
		Critical:   true,
		ModuleName: "deckcast",
	})
}

// dsShipTimeout — 實測 579.8s 的 mp4 整趟 4.96s（ffprobe + volumedetect，633% CPU），
// 約每 2 分鐘影片 1 秒。上限不是憑感覺挑的：`~/.claude/settings.json` 給
// PostToolUse 的 hook timeout 是 **35s**（2026-08-26 讀出來的值），比它長的自訂
// 逾時等於沒有——harness 會先把整個 hook 殺掉，連「查不到」都印不出來。留 7s
// 給同一輪其他 handler。28s 約可涵蓋 55 分鐘的片。
const dsShipTimeout = 28 * time.Second

var (
	// 只認「會生出最終 mp4 的那個動作」。scratchpad 的重寫版一併認（mux_neutral），
	// 因為窄門要守的是產物，不是某一支實作。
	dsMuxRe = regexp.MustCompile(`deckcast\s+mux\b|-m\s+deckcast\.mux\b|mux[-_]neutral`)
	// 查詢型指令（grep / --help / 這支 handler 自己的說明）不算產出動作。
	dsProbeRe   = regexp.MustCompile(`\bgrep\b|\brg\b|\bag\b|--help\b|\bhead\b\s+-`)
	dsProjectRe = dsFlagRe("--project")
	dsRecRe     = dsFlagRe("--rec")
	dsOutRe     = dsFlagRe("--out")
	dsCdRe      = regexp.MustCompile(`(?:^|&&|;|\|\|)\s*cd\s+("[^"]*"|'[^']*'|[^\s;&|]+)`)
)

func dsFlagRe(name string) *regexp.Regexp {
	return regexp.MustCompile(`(?:^|\s)` + regexp.QuoteMeta(name) + `(?:=|\s+)("[^"]*"|'[^']*'|[^\s;&|]+)`)
}

// dsShipReport 對應 gates/ship.py --json-out 寫出來的 sidecar。
type dsShipReport struct {
	Verdict string `json:"verdict"`
	Exit    int    `json:"exit"`
	Checks  []struct {
		ID    string `json:"id"`
		State string `json:"state"`
		Msg   string `json:"msg"`
	} `json:"checks"`
	Measured map[string]any `json:"measured"`
}

func deckcastShipHandle(_, toolName string, toolInput map[string]any, rawInput string) core.HookResult {
	if toolName != "Bash" {
		return core.Allow()
	}
	command, _ := toolInput["command"].(string)
	if command == "" || !dsMuxRe.MatchString(command) {
		return core.Allow()
	}
	if !strings.Contains(command, ".mp4") || dsProbeRe.MatchString(command) {
		return core.Allow()
	}

	bin := dsBinary()
	if bin == "" {
		return dsDegraded("找不到 deckcast 執行檔（~/.local/bin/deckcast 與 PATH 都沒有）")
	}

	cwd := dsCwd(command, rawInput)
	project, why := dsResolve(dsFlagValue(dsProjectRe, command), cwd)
	if why != "" {
		return dsDegraded("推不出 --project：" + why)
	}
	rec, why := dsResolve(dsFlagValue(dsRecRe, command), cwd)
	if why != "" {
		return dsDegraded("推不出 --rec：" + why)
	}
	video, why := dsResolve(dsFlagValue(dsOutRe, command), cwd)
	if why != "" {
		return dsDegraded("推不出成品路徑（mux 的 --out）：" + why)
	}

	sidecar := dsSidecarPath(video)
	res := core.RunCmd([]string{
		bin, "ship",
		"--project", project,
		"--rec", rec,
		"--video", video,
		"--json-out", sidecar,
	}, "", dsShipTimeout, "")

	if res == nil {
		return dsDegraded("deckcast ship 起不來（exec 失敗）")
	}
	if res.TimedOut {
		return dsDegraded(fmt.Sprintf("deckcast ship 超過 %s 未結束，已中止", dsShipTimeout))
	}

	// sidecar 在不在，是「閘跑完了」與「閘根本沒跑」之間唯一不靠句子的分界。
	// ship 只要真的執行到 finish() 就一定寫得出來；寫不出來就別拿 exit code
	// 當 verdict——`deckcast <未知子指令>` 也回 2，跟 UNKNOWN 撞號。
	report, err := dsReadReport(sidecar)
	if err != nil {
		return dsDegraded(fmt.Sprintf("deckcast ship 沒有寫出 sidecar（%v）；exit=%d，stderr 尾巴：%s",
			err, res.ExitCode, dsTail(res.Stderr+res.Stdout, 240)))
	}

	switch report.Verdict {
	case "PASS":
		return core.Notice{
			Tag:    "deckcast-ship",
			Level:  core.LevelInfo,
			Scope:  "出片閘",
			Head:   "PASS — " + dsMeasuredLine(report),
			Detail: "sidecar: " + filepath.Base(sidecar),
		}.Result()
	case "FAIL", "UNKNOWN":
		return core.Block(dsVerdictReason(report, video, sidecar, project, rec))
	default:
		return dsDegraded(fmt.Sprintf("sidecar 的 verdict 認不得：%q（exit=%d）", report.Verdict, report.Exit))
	}
}

// dsVerdictReason 只從結構化欄位組字：verdict、checks[].state/id/msg、measured。
func dsVerdictReason(r *dsShipReport, video, sidecar, project, rec string) string {
	var b strings.Builder
	head := "⚠️ 出片閘 FAIL"
	if r.Verdict == "UNKNOWN" {
		head = "⚠️ 出片閘 UNKNOWN（查不到，不等於通過）"
	}
	fmt.Fprintf(&b, "%s — %s\n", head, filepath.Base(video))
	for _, c := range r.Checks {
		if c.State == "FAIL" || c.State == "UNKNOWN" {
			fmt.Fprintf(&b, "  [%s] %s: %s\n", c.State, c.ID, c.Msg)
		}
	}
	if line := dsMeasuredLine(r); line != "" {
		b.WriteString("  量到的：" + line + "\n")
	}
	b.WriteString("這支 mp4 還不能當成品。修完重跑：\n")
	fmt.Fprintf(&b, "  deckcast ship --project %s --rec %s --video %s\n", project, rec, video)
	b.WriteString("完整結果：" + sidecar)
	return b.String()
}

func dsMeasuredLine(r *dsShipReport) string {
	var parts []string
	for _, k := range []string{"ratio", "video_duration_s", "expected_audio_s", "mean_volume_db"} {
		if v, ok := r.Measured[k]; ok {
			parts = append(parts, k+"="+dsNum(v))
		}
	}
	return strings.Join(parts, " ")
}

func dsNum(v any) string {
	if f, ok := v.(float64); ok {
		return strconv.FormatFloat(f, 'f', -1, 64)
	}
	return fmt.Sprint(v)
}

// dsDegraded 回報「閘自己壞了」。每個 session 第一次 block（訊息保證送達），
// 之後降級成訊息——長期亮紅的閘對下一個真問題是聾的。
func dsDegraded(reason string) core.HookResult {
	msg := "⚠️ 出片閘沒跑起來：" + reason + "\n" +
		"這次 mux 的產物**未經檢查**。手動補一次：\n" +
		"  deckcast ship --project <簡報目錄> --rec <錄影目錄> --video <成品 mp4>"
	marker := dsDegradedMarkerPath()
	if _, err := os.Stat(marker); err == nil {
		// The blocking path keeps the full prose — its reader is the model,
		// which has to act on it. The repeat is the operator's, and by the
		// second time in a session the instructions are already on screen.
		return core.Notice{
			Tag:    "deckcast-ship",
			Level:  core.LevelAlert,
			Scope:  "出片閘",
			Head:   "沒跑起來：" + reason,
			Detail: "這次 mux 的產物未經檢查",
			Action: "deckcast ship --project <簡報目錄> --rec <錄影目錄> --video <成品 mp4>",
		}.Result()
	}
	if err := os.MkdirAll(filepath.Dir(marker), 0o755); err == nil {
		_ = os.WriteFile(marker, []byte(reason), 0o644)
	}
	return core.Block(msg + "\n（同一個 session 這道降級提示只擋這一次。）")
}

func dsDegradedMarkerPath() string {
	home, _ := os.UserHomeDir()
	sid := core.ClaudeSessionID()
	if sid == "" {
		sid = "unknown"
	}
	return filepath.Join(home, ".hook-observatory", "markers", ".deckcast-ship-degraded-"+sid)
}

func dsSidecarPath(video string) string {
	home, _ := os.UserHomeDir()
	base := strings.TrimSuffix(filepath.Base(video), filepath.Ext(video))
	dir := filepath.Join(home, ".hook-observatory", "deckcast-ship")
	_ = os.MkdirAll(dir, 0o755)
	return filepath.Join(dir, fmt.Sprintf("%s-%d.json", base, time.Now().Unix()))
}

func dsReadReport(path string) (*dsShipReport, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var r dsShipReport
	if err := json.Unmarshal(raw, &r); err != nil {
		return nil, err
	}
	if r.Verdict == "" {
		return nil, fmt.Errorf("sidecar 沒有 verdict 欄位")
	}
	return &r, nil
}

func dsBinary() string {
	home, _ := os.UserHomeDir()
	// 執行已知工具釘絕對路徑（bash-safety.md 明列的例外）；LookPath 只是後備。
	p := filepath.Join(home, ".local", "bin", "deckcast")
	if fi, err := os.Stat(p); err == nil && !fi.IsDir() {
		return p
	}
	if found, err := exec.LookPath("deckcast"); err == nil {
		return found
	}
	return ""
}

func dsFlagValue(re *regexp.Regexp, cmd string) string {
	m := re.FindStringSubmatch(cmd)
	if m == nil {
		return ""
	}
	return strings.Trim(m[1], `"'`)
}

// dsResolve 把旗標值變成一個真的存在的絕對路徑，或說出為什麼做不到。
// 回傳空字串＋理由＝「查不到」，呼叫端不可以把它當成通過。
func dsResolve(p, cwd string) (string, string) {
	if p == "" {
		return "", "旗標不在指令裡"
	}
	if strings.ContainsAny(p, "$`") {
		return "", "值裡有未展開的 shell 變數：" + p
	}
	if strings.HasPrefix(p, "~") {
		home, _ := os.UserHomeDir()
		p = filepath.Join(home, strings.TrimPrefix(strings.TrimPrefix(p, "~"), "/"))
	}
	if !filepath.IsAbs(p) {
		if cwd == "" {
			return "", "相對路徑但推不出 cwd：" + p
		}
		p = filepath.Join(cwd, p)
	}
	if _, err := os.Stat(p); err != nil {
		return "", "路徑不存在：" + p
	}
	return p, ""
}

// dsCwd 解指令實際跑在哪。優先信指令自己寫的第一個 `cd`（它就是這條指令的
// 工作目錄），其次才是 hook payload 的 cwd。
//
// 天花板：只取第一個 cd，串了多段 cd 的指令會解錯——解錯的下場是路徑 stat
// 不到，走「查不到」那條，不會誤判成通過。
func dsCwd(cmd, rawInput string) string {
	if m := dsCdRe.FindStringSubmatch(cmd); m != nil {
		p := strings.Trim(m[1], `"'`)
		if !strings.ContainsAny(p, "$`") {
			if strings.HasPrefix(p, "~") {
				home, _ := os.UserHomeDir()
				p = filepath.Join(home, strings.TrimPrefix(strings.TrimPrefix(p, "~"), "/"))
			}
			if fi, err := os.Stat(p); err == nil && fi.IsDir() {
				return p
			}
		}
	}
	var payload map[string]any
	if err := json.Unmarshal([]byte(rawInput), &payload); err == nil {
		if s, ok := payload["cwd"].(string); ok && s != "" {
			return s
		}
	}
	return ""
}

func dsTail(s string, n int) string {
	s = strings.TrimSpace(s)
	if len(s) <= n {
		return s
	}
	return "…" + textutil.TailBytes(s, n)
}
