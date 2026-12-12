package handlers

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestVideoStudioHealthAtDeployment(t *testing.T) {
	notDeployed := t.TempDir()
	if got := videoStudioHealthAt(notDeployed, false); got.Message != "" {
		t.Fatalf("no studio on this machine must be silent: %q", got.Message)
	}
	checkerGone := t.TempDir()
	if err := os.MkdirAll(filepath.Join(checkerGone, "workshop/studio/video"), 0o755); err != nil {
		t.Fatal(err)
	}
	got := videoStudioHealthAt(checkerGone, false)
	if !strings.Contains(got.Message, "影片 studio 檢查跑不完") || !strings.Contains(got.Message, "studio_check.py") {
		t.Fatalf("studio present but checker missing must say it cannot check: %q", got.Message)
	}
}

func TestVideoStudioReport(t *testing.T) {
	tests := []struct {
		name, input  string
		exit         int
		runErr       bool
		want, absent string
	}{
		{"pass", `{"status":"pass"}`, 0, false, "", "影片"},
		{"fail", `{"status":"fail","unregistered":["/tmp/orphan"],"broken":[{"file":"README.md","line":3,"path":"missing.md"}],"invalid":[]}`, 1, false, "影片 studio 有 1 處未登記、1 處斷鏈", "格式錯"},
		{"unknown", `{"status":"unknown","reason":"README 不存在"}`, 2, false, "影片 studio 檢查跑不完", "未登記"},
		{"bad JSON", `{`, 2, false, "影片 studio 檢查跑不完", "未登記"},
		{"timeout", "逾時", -1, true, "影片 studio 檢查跑不完", "未登記"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := videoStudioReport(tt.input, tt.exit, tt.runErr, false)
			if !strings.Contains(got.Message, tt.want) || (tt.absent != "" && strings.Contains(got.Message, tt.absent)) {
				t.Fatalf("message = %q, want %q, absent %q", got.Message, tt.want, tt.absent)
			}
			if tt.name == "pass" && got.Message != "" {
				t.Fatalf("pass must be silent: %+v", got)
			}
			if tt.name == "fail" && (!strings.Contains(got.Message, "orphan") || !strings.Contains(got.Message, "README.md:3 → missing.md")) {
				t.Fatalf("missing detail: %q", got.Message)
			}
		})
	}
}
