package handlers

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func dcrEnv(t *testing.T, session string) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	// Canonical name set, legacy cleared — otherwise the ambient session id
	// of whoever runs the suite decides the marker path.
	t.Setenv("CLAUDE_CODE_SESSION_ID", session)
	t.Setenv("CLAUDE_SESSION_ID", "")
	bin := filepath.Join(home, ".local", "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bin, "deckcast"), []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return home
}

func dcrWrite(path, content string) (string, map[string]any) {
	return path, map[string]any{"file_path": path, "content": content}
}

func pad(n int) string { return strings.Repeat("# filler\n", n) }

func TestDeckcastRewriteBlocksRecorderRewrite(t *testing.T) {
	dcrEnv(t, "s1")
	body := "from playwright.sync_api import sync_playwright\n" +
		"page.click('.auto-gate')\n" +
		"ctx = browser.new_context(record_video_dir=out)\n" +
		"json.load(open('steps.json'))\n" + pad(50)
	_, in := dcrWrite("/private/tmp/claude-501/x/scratchpad/rec_neutral.py", body)

	res := deckcastRewriteHandle("PreToolUse", "Write", in, "{}")
	if !res.IsBlock() {
		t.Fatalf("錄影重寫要擋下來, got %+v", res)
	}
	if !strings.Contains(res.Reason, "deckcast record") {
		t.Errorf("要指名既有子指令:\n%s", res.Reason)
	}
}

func TestDeckcastRewriteIsOneShotPerSubcommand(t *testing.T) {
	dcrEnv(t, "s2")
	body := "from playwright.sync_api import sync_playwright\npage.click('.auto-gate')\n" + pad(50)
	_, in := dcrWrite("/tmp/scratch/rec.py", body)

	if res := deckcastRewriteHandle("PreToolUse", "Write", in, "{}"); !res.IsBlock() {
		t.Fatal("第一次要擋")
	}
	if res := deckcastRewriteHandle("PreToolUse", "Write", in, "{}"); res.IsBlock() {
		t.Fatal("第二次要放行——否則確定不能用的人會被卡死")
	}

	// 另一個子指令仍然各擋一次，marker 是 (session, sub) 兩個維度。
	mux := "subprocess.run(['ffmpeg', ...])\nsteps.json\nnarration.m4a\n" + pad(50)
	_, in2 := dcrWrite("/tmp/scratch/mux.py", mux)
	if res := deckcastRewriteHandle("PreToolUse", "Write", in2, "{}"); !res.IsBlock() {
		t.Fatal("不同子指令要各自擋一次")
	}
}

func TestDeckcastRewriteLeavesReuseAlone(t *testing.T) {
	dcrEnv(t, "s3")
	// 已經在用 synth_checked 的腳本不該被擋——它重寫的是每次都不同的策略，
	// PIPELINE-LAYERING 衝突②已經判過不做 `deckcast synth`。
	body := "from deckcast.speech import synth_checked\n" +
		"r = urllib.request.urlopen('http://127.0.0.1:10201/synthesize')\n" +
		"ok, ratio = synth_checked(text, mp3)\n" + pad(50)
	_, in := dcrWrite("/tmp/scratch/synth_neutral.py", body)
	if res := deckcastRewriteHandle("PreToolUse", "Write", in, "{}"); res.IsBlock() {
		t.Fatalf("已經重用核心的腳本不該被擋:\n%s", res.Reason)
	}
}

func TestDeckcastRewriteIgnoresOutOfScopeWrites(t *testing.T) {
	dcrEnv(t, "s4")
	rec := "from playwright.sync_api import sync_playwright\npage.click('.auto-gate')\n"

	cases := []struct {
		name string
		path string
		body string
	}{
		{"專案內的正當工作", "/Users/x/workshop/libs/deckcast/deckcast/record.py", rec + pad(50)},
		{"太短的探針", "/tmp/scratch/probe.py", rec},
		{"不是 py", "/tmp/scratch/rec.sh", rec + pad(50)},
		{"跟這條鏈無關", "/tmp/scratch/analyze.py", "import numpy\nplt.plot(xs, ys)\n" + pad(60)},
	}
	for _, c := range cases {
		_, in := dcrWrite(c.path, c.body)
		if res := deckcastRewriteHandle("PreToolUse", "Write", in, "{}"); res.IsBlock() {
			t.Errorf("%s 不該被擋:\n%s", c.name, res.Reason)
		}
	}
}

func TestDeckcastRewriteStaysQuietWhenDeckcastIsNotInstalled(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("CLAUDE_CODE_SESSION_ID", "s5")
	t.Setenv("CLAUDE_SESSION_ID", "")
	t.Setenv("PATH", filepath.Join(home, "nope"))
	body := "from playwright.sync_api import sync_playwright\npage.click('.auto-gate')\n" + pad(50)
	_, in := dcrWrite("/tmp/scratch/rec.py", body)
	if res := deckcastRewriteHandle("PreToolUse", "Write", in, "{}"); res.IsBlock() {
		t.Fatal("沒裝 deckcast 就沒有東西可以指過去，這時候擋人是錯的")
	}
}

// TestDeckcastRewriteAgainstRealArtifacts 拿這一輪真的被重寫出來的四份檔案當
// 陽性對照。檔案不在就 skip——skip 是「查不到」，不是通過，所以它不會冒充成
// 一次成功的驗收。
func TestDeckcastRewriteAgainstRealArtifacts(t *testing.T) {
	root := os.Getenv("DECKCAST_SCRATCHPAD")
	if root == "" {
		t.Skip("查不到：未設 DECKCAST_SCRATCHPAD，跳過真實檔案對照")
	}
	want := map[string]string{
		"rec_neutral.py":   "record",
		"mux_neutral.py":   "mux",
		"srt_neutral.py":   "srt",
		"align_check.py":   "speech.synth_checked",
		"synth_neutral.py": "", // 已經在重用核心，應該不命中
	}
	for name, sub := range want {
		raw, err := os.ReadFile(filepath.Join(root, name))
		if err != nil {
			t.Logf("查不到 %s：%v", name, err)
			continue
		}
		got := dcrMatch(string(raw))
		gotSub := ""
		if got != nil {
			gotSub = got.sub
		}
		if gotSub != sub {
			t.Errorf("%s → 判成 %q，預期 %q", name, gotSub, sub)
		} else {
			t.Logf("%s → %q ✓ (%d 行)", name, gotSub, strings.Count(string(raw), "\n")+1)
		}
	}
}
