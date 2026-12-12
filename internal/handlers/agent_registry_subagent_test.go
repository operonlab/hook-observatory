package handlers

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

func subagentTestDir(root, sid string) string {
	return filepath.Join(root, "subagents", "claude-"+agentRegistryKey(sid))
}

func TestSubagentLifecycle(t *testing.T) {
	root := withRegistryDir(t)
	t.Setenv("TMUX_PANE", "%42")
	const sid, id = "subagent-session", "a092a0d1184f304b6"
	main := filepath.Join(root, "claude-"+agentRegistryKey(sid)+".json")
	start := fmt.Sprintf(`{"session_id":%q,"agent_id":%q,"agent_type":"Explore"}`, sid, id)
	agentRegistryHandle("SubagentStart", "", nil, start)
	if _, err := os.Stat(main); !os.IsNotExist(err) {
		t.Fatalf("start touched main: %v", err)
	}
	path := filepath.Join(subagentTestDir(root, sid), id+".json")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var rec map[string]any
	if err := json.Unmarshal(data, &rec); err != nil {
		t.Fatal(err)
	}
	if rec["agent_type"] != "Explore" || rec["tmux_pane"] != "%42" || rec["session_id"] != sid || rec["pid"].(float64) != float64(os.Getppid()) || rec["started"].(float64) <= 0 {
		t.Fatalf("record: %v", rec)
	}
	seed := []byte("exact bytes")
	if err := os.WriteFile(main, seed, 0o644); err != nil {
		t.Fatal(err)
	}
	agentRegistryHandle("SubagentStart", "", nil, start)
	agentRegistryHandle("SubagentStop", "", nil, start)
	agentRegistryHandle("SubagentStop", "", nil, start)
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("stop did not remove: %v", err)
	}
	got, err := os.ReadFile(main)
	if err != nil || string(got) != string(seed) {
		t.Fatalf("main changed: %q %v", got, err)
	}
}

func TestSubagentInvalidIDsAndHeadless(t *testing.T) {
	for _, id := range []string{"", "../x", "_bg", "a/b"} {
		t.Run(id, func(t *testing.T) {
			root := withRegistryDir(t)
			agentRegistryHandle("SubagentStart", "", nil, fmt.Sprintf(`{"session_id":"abc12345","agent_id":%q}`, id))
			entries, err := os.ReadDir(root)
			if err != nil {
				t.Fatal(err)
			}
			if len(entries) != 0 {
				t.Fatalf("invalid id wrote files: %v", entries)
			}
		})
	}
	root := withRegistryDir(t)
	t.Setenv("CLAUDE_HEADLESS_NO_REGISTRY", "1")
	agentRegistryHandle("SubagentStart", "", nil, `{"session_id":"abc12345","agent_id":"valid"}`)
	entries, err := os.ReadDir(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("headless wrote files: %v", entries)
	}
}

func TestSubagentStopReconcile(t *testing.T) {
	for _, tc := range []struct {
		name, tasks                 string
		wantA, wantB, wantC, wantBG bool
	}{
		{"running", `[{"id":"A","type":"subagent","status":"running","description":"d"}]`, true, false, true, true},
		{"absent", "", true, true, true, false},
		{"empty", `[]`, false, false, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := withRegistryDir(t)
			const sid = "stop-test-session"
			dir := subagentTestDir(root, sid)
			if err := os.MkdirAll(dir, 0o755); err != nil {
				t.Fatal(err)
			}
			for _, item := range []struct {
				id      string
				started int64
			}{{"A", time.Now().Unix() - 60}, {"B", time.Now().Unix() - 60}, {"C", time.Now().Unix()}} {
				body := fmt.Sprintf(`{"agent_id":%q,"started":%d}`, item.id, item.started)
				if err := os.WriteFile(filepath.Join(dir, item.id+".json"), []byte(body), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			raw := fmt.Sprintf(`{"session_id":%q`, sid)
			if tc.tasks != "" {
				raw += `,"background_tasks":` + tc.tasks
			}
			raw += `}`
			agentRegistryHandle("Stop", "", nil, raw)
			for _, check := range []struct {
				name string
				want bool
			}{{"A.json", tc.wantA}, {"B.json", tc.wantB}, {"C.json", tc.wantC}, {"_bg.json", tc.wantBG}} {
				_, err := os.Stat(filepath.Join(dir, check.name))
				if (err == nil) != check.want {
					t.Errorf("%s exists=%v want=%v", check.name, err == nil, check.want)
				}
			}
			if tc.name == "running" {
				data, err := os.ReadFile(filepath.Join(dir, "_bg.json"))
				if err != nil || !json.Valid(data) {
					t.Fatalf("snapshot: %s %v", data, err)
				}
				var snap struct {
					Tasks []struct{ ID, Description string }
				}
				_ = json.Unmarshal(data, &snap)
				if len(snap.Tasks) != 1 || snap.Tasks[0].ID != "A" || snap.Tasks[0].Description != "d" {
					t.Fatalf("snapshot: %s", data)
				}
			}
		})
	}
}

// The subagent dir is shared by every process resumed under one session id, so
// SessionEnd may only drop this process's files (and dead ones), whoever owns
// the main registry file; a live sibling's subagents must stay on the deck.
func TestSubagentSessionEndOwnership(t *testing.T) {
	dead := exec.Command("true")
	if err := dead.Run(); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name             string
		mainPid          int
		sibling, wantDir bool
	}{
		{"own main, no sibling", os.Getppid(), false, false},
		{"foreign main, no sibling", 1, false, false},
		{"own main, live sibling", os.Getppid(), true, true},
		{"foreign main, live sibling", 1, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := withRegistryDir(t)
			const sid = "session-end-test"
			dir := subagentTestDir(root, sid)
			if err := os.MkdirAll(dir, 0o755); err != nil {
				t.Fatal(err)
			}
			main := filepath.Join(root, "claude-"+agentRegistryKey(sid)+".json")
			if err := os.WriteFile(main, []byte(fmt.Sprintf(`{"pid":%d}`, tc.mainPid)), 0o644); err != nil {
				t.Fatal(err)
			}
			files := map[string]int{"own": os.Getppid(), "dead": dead.Process.Pid}
			if tc.sibling {
				files["sibling"] = 1 // launchd: always alive, kill(1,0) answers EPERM
			}
			for id, pid := range files {
				writeSubagentFixture(t, dir, id, pid)
			}
			agentRegistryHandle("SessionEnd", "", nil, fmt.Sprintf(`{"session_id":%q}`, sid))
			if _, err := os.Stat(dir); (err == nil) != tc.wantDir {
				t.Fatalf("dir exists=%v want %v", err == nil, tc.wantDir)
			}
			for id := range files {
				_, err := os.Stat(filepath.Join(dir, id+".json"))
				if keep := id == "sibling"; (err == nil) != keep {
					t.Fatalf("%s exists=%v want %v", id, err == nil, keep)
				}
			}
		})
	}
}

func writeSubagentFixture(t *testing.T, dir, id string, pid int) {
	t.Helper()
	rec := fmt.Sprintf(`{"v":1,"agent_id":%q,"pid":%d,"started":%d}`, id, pid, time.Now().Unix()-60)
	if err := os.WriteFile(filepath.Join(dir, id+".json"), []byte(rec), 0o644); err != nil {
		t.Fatal(err)
	}
}
