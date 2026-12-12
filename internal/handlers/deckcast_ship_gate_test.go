package handlers

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/joneshong/hook-observatory/internal/core"
)

// fakeDeckcast 安裝一支假的 deckcast 到 $HOME/.local/bin，讓測試走完整條
// 「找 binary → 跑 ship → 讀 sidecar」的路，而不是只測 regexp。
// sidecar 內容與 exit code 由環境變數控制，所以每個三態分支都能點名重現。
func fakeDeckcast(t *testing.T, home, sidecarJSON, exitCode string) {
	t.Helper()
	bin := filepath.Join(home, ".local", "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	script := "#!/bin/sh\n" +
		"OUT=\"\"\n" +
		"while [ $# -gt 0 ]; do case \"$1\" in --json-out) OUT=\"$2\"; shift 2;; *) shift;; esac; done\n" +
		"if [ -n \"$FAKE_SIDECAR\" ] && [ -n \"$OUT\" ]; then printf '%s' \"$FAKE_SIDECAR\" > \"$OUT\"; fi\n" +
		"exit ${FAKE_EXIT:-0}\n"
	if err := os.WriteFile(filepath.Join(bin, "deckcast"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FAKE_SIDECAR", sidecarJSON)
	t.Setenv("FAKE_EXIT", exitCode)
}

// dsFixture 建一個看起來像真的簡報專案 + 錄影目錄 + 成品 mp4。
func dsFixture(t *testing.T) (home, project, rec, video string) {
	t.Helper()
	home = t.TempDir()
	t.Setenv("HOME", home)
	// Canonical name set, legacy cleared — otherwise the ambient session id
	// of whoever runs the suite decides the marker path.
	t.Setenv("CLAUDE_CODE_SESSION_ID", "test-session")
	t.Setenv("CLAUDE_SESSION_ID", "")
	project = filepath.Join(home, "proj", "presentation")
	rec = filepath.Join(home, "proj", "rec")
	video = filepath.Join(home, "proj", "preview", "out.mp4")
	for _, d := range []string{project, rec, filepath.Dir(video)} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(video, []byte("not really an mp4"), 0o644); err != nil {
		t.Fatal(err)
	}
	return
}

func dsCmd(project, rec, video string) string {
	return "deckcast mux --project " + project + " --rec " + rec + " --out " + video
}

func dsCall(cmd string) core.HookResult {
	return deckcastShipHandle("PostToolUse", "Bash",
		map[string]any{"command": cmd}, `{"tool_name":"Bash"}`)
}

func TestDeckcastShipIgnoresNonProducingCommands(t *testing.T) {
	home, project, rec, video := dsFixture(t)
	fakeDeckcast(t, home, `{"verdict":"FAIL"}`, "1")

	for _, cmd := range []string{
		"ls -la",
		"deckcast gate --project " + project,
		"grep -rn 'deckcast mux' . # out.mp4",
		"deckcast mux --help",
		"deckcast mux --project " + project + " --rec " + rec + " --out x.mkv",
	} {
		if res := dsCall(cmd); res.IsBlock() {
			t.Errorf("不該攔的指令被攔了: %s", cmd)
		}
	}
	_ = video
}

func TestDeckcastShipPassIsNotABlock(t *testing.T) {
	home, project, rec, video := dsFixture(t)
	fakeDeckcast(t, home, `{"verdict":"PASS","exit":0,"checks":[],`+
		`"measured":{"ratio":1.058,"mean_volume_db":-20.0}}`, "0")

	res := deckcastShipHandle("PostToolUse", "Bash",
		map[string]any{"command": dsCmd(project, rec, video)}, "{}")
	if res.IsBlock() {
		t.Fatalf("PASS 不該 block: %+v", res)
	}
	if !strings.Contains(res.Message, "PASS") || !strings.Contains(res.Message, "ratio=1.058") {
		t.Errorf("PASS 訊息要帶量到的值，got %q", res.Message)
	}
}

func TestDeckcastShipFailBlocksWithStructuredReason(t *testing.T) {
	home, project, rec, video := dsFixture(t)
	fakeDeckcast(t, home, `{"verdict":"FAIL","exit":1,"checks":[`+
		`{"id":"fresh","state":"FAIL","msg":"成品比來源舊 4212s"},`+
		`{"id":"exists","state":"PASS","msg":"在"}],`+
		`"measured":{"ratio":1.058}}`, "1")

	res := deckcastShipHandle("PostToolUse", "Bash",
		map[string]any{"command": dsCmd(project, rec, video)}, "{}")
	if !res.IsBlock() {
		t.Fatalf("FAIL 必須 block, got %+v", res)
	}
	// verdict 與逐項 check 都來自 sidecar 欄位，不是從句子裡撈的。
	for _, want := range []string{"FAIL", "fresh", "成品比來源舊", "deckcast ship --project"} {
		if !strings.Contains(res.Reason, want) {
			t.Errorf("block 理由缺 %q\n%s", want, res.Reason)
		}
	}
	if strings.Contains(res.Reason, "exists") {
		t.Errorf("通過的 check 不該混進理由裡:\n%s", res.Reason)
	}
}

func TestDeckcastShipUnknownIsNotFoldedIntoPass(t *testing.T) {
	home, project, rec, video := dsFixture(t)
	fakeDeckcast(t, home, `{"verdict":"UNKNOWN","exit":2,"checks":[`+
		`{"id":"ratio","state":"UNKNOWN","msg":"讀不到旁白長度表"}],"measured":{}}`, "2")

	res := deckcastShipHandle("PostToolUse", "Bash",
		map[string]any{"command": dsCmd(project, rec, video)}, "{}")
	if !res.IsBlock() {
		t.Fatalf("UNKNOWN 不能當成通過, got %+v", res)
	}
	if !strings.Contains(res.Reason, "UNKNOWN") || !strings.Contains(res.Reason, "不等於通過") {
		t.Errorf("UNKNOWN 要講明它不是通過:\n%s", res.Reason)
	}
}

// 未知子指令與 UNKNOWN 都是 exit 2；分辨它們的是 sidecar 在不在，不是 exit code。
func TestDeckcastShipMissingSidecarIsGateFailureNotUnknown(t *testing.T) {
	home, project, rec, video := dsFixture(t)
	fakeDeckcast(t, home, "", "2") // 什麼都不寫，模擬 unknown subcommand

	res := deckcastShipHandle("PostToolUse", "Bash",
		map[string]any{"command": dsCmd(project, rec, video)}, "{}")
	if !res.IsBlock() {
		t.Fatalf("閘沒跑起來要 block 一次, got %+v", res)
	}
	if !strings.Contains(res.Reason, "沒跑起來") || !strings.Contains(res.Reason, "未經檢查") {
		t.Errorf("要說出「閘沒跑」而不是「驗過了」:\n%s", res.Reason)
	}

	// 第二次降級成訊息——長期亮紅的閘對下一個真問題是聾的。
	res2 := deckcastShipHandle("PostToolUse", "Bash",
		map[string]any{"command": dsCmd(project, rec, video)}, "{}")
	if res2.IsBlock() {
		t.Errorf("同一個 session 的降級提示只該擋一次")
	}
	if res2.Message == "" {
		t.Errorf("降級之後仍要留下訊息，不可以靜默")
	}
}

func TestDeckcastShipUnexpandedShellVarIsUnknownNotPass(t *testing.T) {
	home, project, rec, video := dsFixture(t)
	fakeDeckcast(t, home, `{"verdict":"PASS","exit":0}`, "0")

	res := deckcastShipHandle("PostToolUse", "Bash",
		map[string]any{"command": `deckcast mux --project "$P" --rec ` + rec + " --out " + video}, "{}")
	if !res.IsBlock() {
		t.Fatalf("推不出參數不能靜默放過, got %+v", res)
	}
	if !strings.Contains(res.Reason, "未展開的 shell 變數") {
		t.Errorf("要說出為什麼推不出來:\n%s", res.Reason)
	}
	_ = project
}

func TestDeckcastShipResolvesRelativePathsFromLeadingCd(t *testing.T) {
	home, project, rec, video := dsFixture(t)
	fakeDeckcast(t, home, `{"verdict":"PASS","exit":0,"measured":{"ratio":1.0}}`, "0")

	root := filepath.Join(home, "proj")
	cmd := "cd " + root + " && mkdir -p preview ; deckcast mux --project presentation --rec rec --out preview/out.mp4"
	res := deckcastShipHandle("PostToolUse", "Bash", map[string]any{"command": cmd}, "{}")
	if res.IsBlock() {
		t.Fatalf("相對路徑 + cd 應該解得出來, got %s", res.Reason)
	}
	if !strings.Contains(res.Message, "PASS") {
		t.Errorf("got %q", res.Message)
	}
	_, _, _ = project, rec, video
}

// TestDeckcastShipLive 拿真的 deckcast、真的簡報專案、真的成品跑一次完整路徑。
// 假 binary 只證明 handler 的分支對，證明不了它跟真的 ship 對得上——這一支才
// 證明「攔到指令 → 推出參數 → 跑起 ship → 讀回 sidecar」整條是通的。
// 沒給指令就 skip：skip 是「查不到」，不冒充成通過。
func TestDeckcastShipLive(t *testing.T) {
	cmd := os.Getenv("DECKCAST_LIVE_MUX_CMD")
	if cmd == "" {
		t.Skip("查不到：未設 DECKCAST_LIVE_MUX_CMD，跳過真實產物對照")
	}
	t.Setenv("CLAUDE_CODE_SESSION_ID", "t8-live-probe")
	t.Setenv("CLAUDE_SESSION_ID", "")
	res := deckcastShipHandle("PostToolUse", "Bash", map[string]any{"command": cmd}, "{}")
	t.Logf("block=%v\nmessage=%s\nreason=%s", res.IsBlock(), res.Message, res.Reason)
	if res.IsBlock() {
		t.Fatalf("真實成品應該過閘，卻被擋：%s", res.Reason)
	}
	if !strings.Contains(res.Message, "PASS") {
		t.Fatalf("沒拿到 PASS：%q", res.Message)
	}
}

func TestDeckcastShipNoBinaryDegradesLoudly(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("CLAUDE_CODE_SESSION_ID", "test-session-nobin")
	t.Setenv("CLAUDE_SESSION_ID", "")
	t.Setenv("PATH", filepath.Join(home, "empty-bin"))
	project := filepath.Join(home, "p")
	rec := filepath.Join(home, "r")
	video := filepath.Join(home, "v.mp4")
	_ = os.MkdirAll(project, 0o755)
	_ = os.MkdirAll(rec, 0o755)
	_ = os.WriteFile(video, []byte("x"), 0o644)

	res := deckcastShipHandle("PostToolUse", "Bash",
		map[string]any{"command": dsCmd(project, rec, video)}, "{}")
	if !res.IsBlock() {
		t.Fatalf("找不到 deckcast 要大聲說, got %+v", res)
	}
	if !strings.Contains(res.Reason, "找不到 deckcast 執行檔") {
		t.Errorf("got %s", res.Reason)
	}
}
