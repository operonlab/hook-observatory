package handlers

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/joneshong/hook-observatory/internal/core"
)

func captionFixture(t *testing.T) (string, string) {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("CLAUDE_CODE_SESSION_ID", strings.ReplaceAll(t.Name(), "/", "-"))
	t.Setenv("WORKSHOP_DISABLE_CAPTIONGATE", "")
	video := filepath.Join(dir, "sample.mp4")
	if err := os.WriteFile(video, []byte("video"), 0600); err != nil {
		t.Fatal(err)
	}
	return dir, video
}
func captionFake(t *testing.T, dir string, exit int) {
	t.Helper()
	path := filepath.Join(dir, "fake-checker.sh")
	script := fmt.Sprintf("#!/bin/sh\necho checker-result\nexit %d\n", exit)
	if err := os.WriteFile(path, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("WORKSHOP_CAPTION_CHECKER", path)
	t.Setenv("WORKSHOP_CAPTION_PYTHON", "/bin/sh")
}
func captionCall(name string, input map[string]any, cwd string) core.HookResult {
	return captionShipHandle("PreToolUse", name, input, fmt.Sprintf(`{"cwd":%q}`, cwd))
}
func TestCaptionShipSendUserFile(t *testing.T) {
	dir, video := captionFixture(t)
	if r := captionCall("SendUserFile", map[string]any{"files": []string{"readme.txt"}}, dir); r.IsBlock() {
		t.Fatal(r)
	}
	r := captionCall("SendUserFile", map[string]any{"files": []string{video}}, dir)
	if !r.IsBlock() || !strings.Contains(r.Reason, "sample.srt") {
		t.Fatal(r)
	}
}
func TestCaptionShipNoCaptions(t *testing.T) {
	dir, video := captionFixture(t)
	path := filepath.Join(dir, "sample.nocaptions")
	if err := os.WriteFile(path, []byte("silent film\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if r := captionCall("SendUserFile", map[string]any{"files": []string{video}}, dir); r.IsBlock() || !strings.Contains(r.Message, "silent film") {
		t.Fatal(r)
	}
	if err := os.WriteFile(path, []byte(" \n"), 0600); err != nil {
		t.Fatal(err)
	}
	if r := captionCall("SendUserFile", map[string]any{"files": []string{video}}, dir); !r.IsBlock() {
		t.Fatal(r)
	}
}
func TestCaptionShipCheckerCodes(t *testing.T) {
	for _, code := range []int{0, 1, 2} {
		t.Run(fmt.Sprint(code), func(t *testing.T) {
			dir, video := captionFixture(t)
			if err := os.WriteFile(filepath.Join(dir, "sample.srt"), []byte("cue"), 0600); err != nil {
				t.Fatal(err)
			}
			captionFake(t, dir, code)
			r := captionCall("SendUserFile", map[string]any{"files": []string{video}}, dir)
			if r.IsBlock() != (code != 0) {
				t.Fatal(r)
			}
			if code == 1 && !strings.Contains(r.Reason, "checker-result") {
				t.Fatal(r)
			}
			if code == 2 && !strings.Contains(r.Reason, "could not check") {
				t.Fatal(r)
			}
		})
	}
}
func TestCaptionShipBrokenOnce(t *testing.T) {
	dir, video := captionFixture(t)
	_ = os.WriteFile(filepath.Join(dir, "sample.srt"), []byte("cue"), 0600)
	t.Setenv("WORKSHOP_CAPTION_CHECKER", filepath.Join(dir, "missing.py"))
	input := map[string]any{"files": []string{video}}
	if r := captionCall("SendUserFile", input, dir); !r.IsBlock() {
		t.Fatal(r)
	}
	if r := captionCall("SendUserFile", input, dir); r.IsBlock() || r.Message == "" {
		t.Fatal(r)
	}
}
func TestCaptionShipKillSwitch(t *testing.T) {
	dir, video := captionFixture(t)
	t.Setenv("WORKSHOP_DISABLE_CAPTIONGATE", "1")
	if r := captionCall("SendUserFile", map[string]any{"files": []string{video}}, dir); r.IsBlock() {
		t.Fatal(r)
	}
}
func TestCaptionShipBash(t *testing.T) {
	dir, _ := captionFixture(t)
	for _, tc := range []struct {
		cmd   string
		block bool
	}{
		{"gbs_run.py upload sample.mp4", true},
		{"grep gbs_run.py upload sample.mp4", false},
		{"gbs_run.py upload sample.mp4 2>&1 | grep -E video_id", true},
		{"cd " + dir + " && yt_upload.py sample.mp4", true},
	} {
		r := captionCall("Bash", map[string]any{"command": tc.cmd}, dir)
		if r.IsBlock() != tc.block {
			t.Fatalf("%s: %+v", tc.cmd, r)
		}
	}
}
func TestCaptionShipYtCaptions(t *testing.T) {
	dir, _ := captionFixture(t)
	captionFake(t, dir, 1)
	r := captionCall("Bash", map[string]any{"command": "yt_captions.py video-id lang=bad.srt"}, dir)
	if !r.IsBlock() || !strings.Contains(r.Reason, "checker-result") {
		t.Fatal(r)
	}
}
func TestCaptionShipRelativeCwd(t *testing.T) {
	dir, _ := captionFixture(t)
	r := captionCall("SendUserFile", map[string]any{"files": []string{"sample.mp4"}}, dir)
	if !r.IsBlock() {
		t.Fatal(r)
	}
}
func TestCaptionShipRealJSON(t *testing.T) {
	dir, video := captionFixture(t)
	_, file, _, _ := runtime.Caller(0)
	checker := filepath.Clean(filepath.Join(filepath.Dir(file), "../../../../studio/video/shared/qa/caption_check.py"))
	python := filepath.Join(os.Getenv("USER_HOME_FOR_CAPTION_TEST"), ".local/bin/python3")
	if python == ".local/bin/python3" {
		python = "/Users/joneshong/.local/bin/python3"
	}
	if _, err := os.Stat(checker); err != nil {
		t.Skip(err)
	}
	if _, err := os.Stat(python); err != nil {
		t.Skip(err)
	}
	t.Setenv("WORKSHOP_CAPTION_CHECKER", checker)
	t.Setenv("WORKSHOP_CAPTION_PYTHON", python)
	content := `[{"start":0,"end":2,"zh":"這是一句超過二十三個中文字而且沒有分段的完整旁白字幕內容啊。"}]`
	if err := os.WriteFile(filepath.Join(dir, "sample.subs.json"), []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
	r := captionCall("SendUserFile", map[string]any{"files": []string{video}}, dir)
	if !r.IsBlock() || !strings.Contains(r.Reason, "cue 1.zh") {
		t.Fatal(r)
	}
}
