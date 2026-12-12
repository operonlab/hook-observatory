package handlers

// deckcast_rewrite_gate.go — 擋「已經有、也用過，還是再寫一份」的那條路。
//
// 為什麼是 block 不是提示：PIPELINE-LAYERING 第四節把這題列成三個互斥診斷，並
// 說「若 C 成立 → 步驟 1、4 全是白工，唯一還可能有效的是窄門」。C 這一輪被
// transcript 證實了（2026-08-26 覆核，同一個 session 的紀錄）：
//
//	08-21 02:58 / 03:00 / 03:09  `python -m deckcast.record`  EXIT=0
//	08-21 03:01                  `python -m deckcast.mux`     EXIT=0
//	08-23 12:16                  `python -m deckcast.mux`     EXIT=0，產出 587.78s 的成品
//	08-24 23:37 / 23:39 / 23:56  scratchpad 重寫 rec/mux/srt 三份，共 226 行
//
// 模組被找到、被成功呼叫過、三天後仍然被重寫一遍。所以「加指標」「補 --help」
// 這類提示型解法在這條路徑上已經被實測否證了——訊息不夠，動作要做不完才行。
//
// 成本控制：一個 session 對同一個子指令只擋一次。擋下時 marker 先寫再回，所以
// 「確定既有模組不能用」的人只要原樣再送一次就過得去。這樣它既是真窄門
// （第一次一定做不完），又不會變成長期亮紅、對下一個真問題發聾的東西（§4）。

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/joneshong/hook-observatory/internal/core"
)

func init() {
	core.Register("PreToolUse", core.Entry{
		Matcher:    "Write",
		Handler:    deckcastRewriteHandle,
		Critical:   true,
		ModuleName: "deckcast",
	})
}

// dcrMinLines — 低於這個行數的東西是探針不是重造。實測四份重寫版是
// 49 / 51 / 84 / 93 行，取 40 留餘裕。
const dcrMinLines = 40

type dcrRule struct {
	sub    string   // deckcast 子指令（或模組路徑）
	need   []string // 全部要命中
	anyOf  []string // 至少 minAny 個命中
	minAny int
	absent []string // 命中任何一個就不算——那表示它已經在重用核心了
	hint   string
}

// 順序＝優先序，先命中的先算。record 排在 mux 前面，因為錄影腳本也會提到
// steps.json。
var dcrRules = []dcrRule{
	{
		sub:    "record",
		anyOf:  []string{"playwright", "page.click", "auto-gate", "record_video", ".webm"},
		minAny: 2,
		hint:   "deckcast record --project <簡報目錄> --out <錄影目錄> [--from CH.STEP] [--to CH.STEP]",
	},
	{
		sub:  "mux",
		need: []string{"ffmpeg", "steps.json", "narration"},
		hint: "deckcast mux --project <簡報目錄> --rec <錄影目錄> --out <成品 mp4> [--tail 1.8] [--crf 19]",
	},
	{
		sub:    "srt",
		need:   []string{"steps.json"},
		anyOf:  []string{".srt", "cue", "cuesplit"},
		minAny: 2,
		hint:   "deckcast srt --project <簡報目錄> --rec <錄影目錄> --out <字幕 srt>",
	},
	{
		sub:    "speech.synth_checked",
		anyOf:  []string{"whisper", "10201", "/synthesize"},
		minAny: 1,
		absent: []string{"synth_checked"},
		hint:   "from deckcast.speech import synth_checked  # 合成＋回讀＋繁簡正規化都在裡面（speech.norm）",
	},
	{
		sub:    "ship",
		anyOf:  []string{"mean_volume", "volumedetect"},
		minAny: 1,
		hint:   "deckcast ship --project <簡報目錄> --rec <錄影目錄> --video <成品 mp4>",
	},
}

func deckcastRewriteHandle(_, toolName string, toolInput map[string]any, _ string) core.HookResult {
	if toolName != "Write" {
		return core.Allow()
	}
	filePath, _ := toolInput["file_path"].(string)
	content, _ := toolInput["content"].(string)
	if !dcrIsScratchPy(filePath) {
		return core.Allow()
	}
	if strings.Count(content, "\n")+1 < dcrMinLines {
		return core.Allow()
	}

	rule := dcrMatch(content)
	if rule == nil {
		return core.Allow()
	}
	// deckcast 沒裝就沒有東西可以指過去——這時候擋人是錯的。
	if dsBinary() == "" {
		return core.Allow()
	}

	marker := dcrMarkerPath(rule.sub)
	if _, err := os.Stat(marker); err == nil {
		return core.Allow() // 這個 session 對這個子指令已經擋過一次
	}
	if err := os.MkdirAll(filepath.Dir(marker), 0o755); err == nil {
		_ = os.WriteFile(marker, []byte(filePath), 0o644)
	} else {
		// marker 寫不了就不擋——擋了之後放不了行，會把人卡死。
		return core.Notice{
			Tag:    "deckcast-rewrite",
			Level:  core.LevelAlert,
			Scope:  "deckcast",
			Head:   fmt.Sprintf("已經有 `%s`，這次不擋", rule.sub),
			Detail: "marker 寫不進 " + marker,
		}.Result()
	}

	return core.Block(fmt.Sprintf(
		"⚠️ deckcast 已經有這一支：`%s`\n"+
			"  %s\n"+
			"要寫的是 %s（%d 行）。這條鏈現存錄影 4 份、合成 4 份、燒字幕 4 份、閘 6 份——\n"+
			"重寫一份的代價不只是行數，是那份新的複本不會帶著既有模組修過的偏差\n"+
			"（繁簡正規化、數字收斂、strip_comments、三態 verdict 都只活在 SDK 裡）。\n"+
			"確定既有模組真的不能用，就把同一個檔案原樣再送一次——這道閘每個 session\n"+
			"每個子指令只擋一次，第二次直接放行；順手把 delta 記下來，那就是要修既有\n"+
			"模組的規格。",
		rule.sub, rule.hint, filePath, strings.Count(content, "\n")+1))
}

func dcrMatch(content string) *dcrRule {
	lower := strings.ToLower(content)
	for i := range dcrRules {
		r := &dcrRules[i]
		if dcrAnyPresent(lower, r.absent) {
			continue
		}
		if !dcrAllPresent(lower, r.need) {
			continue
		}
		if r.minAny > 0 && dcrCountPresent(lower, r.anyOf) < r.minAny {
			continue
		}
		return r
	}
	return nil
}

func dcrAllPresent(s string, toks []string) bool {
	for _, t := range toks {
		if !strings.Contains(s, strings.ToLower(t)) {
			return false
		}
	}
	return true
}

func dcrAnyPresent(s string, toks []string) bool {
	for _, t := range toks {
		if strings.Contains(s, strings.ToLower(t)) {
			return true
		}
	}
	return false
}

func dcrCountPresent(s string, toks []string) int {
	n := 0
	for _, t := range toks {
		if strings.Contains(s, strings.ToLower(t)) {
			n++
		}
	}
	return n
}

// dcrIsScratchPy — 只管暫存區的 .py。專案裡的 .py 是正當工作，不在射程內。
func dcrIsScratchPy(path string) bool {
	if !strings.HasSuffix(path, ".py") {
		return false
	}
	return strings.Contains(path, "/scratchpad/") ||
		strings.HasPrefix(path, "/tmp/") ||
		strings.HasPrefix(path, "/private/tmp/") ||
		strings.HasPrefix(path, "/var/folders/")
}

func dcrMarkerPath(sub string) string {
	home, _ := os.UserHomeDir()
	sid := core.ClaudeSessionID()
	if sid == "" {
		sid = "unknown"
	}
	safe := strings.ReplaceAll(sub, ".", "_")
	return filepath.Join(home, ".hook-observatory", "markers",
		".deckcast-rewrite-"+sid+"-"+safe)
}
