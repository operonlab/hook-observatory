package handlers

import (
	"bufio"
	"bytes"
	"encoding/json"
	"github.com/joneshong/hook-observatory/internal/core"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

func TestOutputsLedger(t *testing.T) {
	dir := t.TempDir()
	ledger := filepath.Join(dir, "state", "ledger.jsonl")
	t.Setenv("AGENT_OUTPUTS_LEDGER", ledger)
	a := filepath.Join(dir, "a.md")
	b := filepath.Join(dir, "b.png")
	for _, p := range []string{a, b} {
		if err := os.WriteFile(p, []byte("hello"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	raw := `{"session_id":"s","cwd":"/tmp/work","tool_use_id":"t","tool_response":{"caption":"caption","attachments":[{"path":"` + a + `","pathValidated":true,"media_type":"text/markdown"},{"path":"` + b + `","pathValidated":true,"media_type":"image/png"},{"path":"` + a + `","pathValidated":false}]}}`
	outputsLedgerHandle("PostToolUse", "Other", nil, raw)
	outputsLedgerHandle("PostToolUse", "SendUserFile", nil, "{")
	if _, err := os.Stat(ledger); !os.IsNotExist(err) {
		t.Fatal("invalid input wrote ledger")
	}
	outputsLedgerHandle("PostToolUse", "SendUserFile", nil, raw)
	data, err := os.ReadFile(ledger)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	if len(lines) != 2 {
		t.Fatalf("want two lines: %s", data)
	}
	idPattern := regexp.MustCompile(`^[0-9a-f]{12}7[0-9a-f]{19}$`)
	for _, line := range lines {
		var rec outputRecord
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			t.Fatal(err)
		}
		if !idPattern.MatchString(rec.ID) || rec.Source != "send" || rec.Caption != "caption" {
			t.Fatalf("bad record: %+v", rec)
		}
	}
	info, err := os.Stat(ledger)
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatalf("ledger mode %v %v", info, err)
	}
	info, err = os.Stat(filepath.Dir(ledger))
	if err != nil || info.Mode().Perm() != 0700 {
		t.Fatalf("directory mode %v %v", info, err)
	}
}
func TestOutputsConcurrentAndRepair(t *testing.T) {
	p := filepath.Join(t.TempDir(), "ledger.jsonl")
	if err := os.WriteFile(p, []byte(`{"partial":`), 0600); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for i := 0; i < 100; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := appendOutputLine(p, []byte(`{"ok":true}`+"\n")); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	f, err := os.Open(p)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	s := bufio.NewScanner(f)
	count := 0
	for s.Scan() {
		count++
		if count == 1 {
			if s.Text() != `{"partial":` {
				t.Fatal(s.Text())
			}
		} else if s.Text() != `{"ok":true}` {
			t.Fatal(s.Text())
		}
	}
	if err := s.Err(); err != nil {
		t.Fatal(err)
	}
	if count != 101 {
		t.Fatal(count)
	}
}

// A record that cannot get the lock in time is lost. The handler has to say so:
// its slog line goes to hook stderr, which nobody sees.
func TestOutputsLedgerLockTimeoutIsReported(t *testing.T) {
	dir := t.TempDir()
	ledger := filepath.Join(dir, "ledger.jsonl")
	t.Setenv("AGENT_OUTPUTS_LEDGER", ledger)
	sent := filepath.Join(dir, "sent.md")
	if err := os.WriteFile(sent, []byte("ok"), 0600); err != nil {
		t.Fatal(err)
	}
	holder, err := os.OpenFile(ledger, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Close()
	if err := syscall.Flock(int(holder.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	orig := outputsLedgerLockWait
	outputsLedgerLockWait = 20 * time.Millisecond
	t.Cleanup(func() { outputsLedgerLockWait = orig })

	raw := `{"tool_response":{"attachments":[{"path":"` + sent + `","pathValidated":true}]}}`
	res := outputsLedgerHandle("PostToolUse", "SendUserFile", nil, raw)
	if res.MessageLevel != core.LevelAlert || !strings.Contains(res.Message, "sent.md") {
		t.Fatalf("a dropped ledger record must be reported, got %+v", res)
	}
	if info, err := os.Stat(ledger); err != nil || info.Size() != 0 {
		t.Fatalf("wrote through a held lock: %v %v", info, err)
	}

	if err := syscall.Flock(int(holder.Fd()), syscall.LOCK_UN); err != nil {
		t.Fatal(err)
	}
	if res := outputsLedgerHandle("PostToolUse", "SendUserFile", nil, raw); res.Message != "" {
		t.Fatalf("a recorded send must stay quiet, got %q", res.Message)
	}
	if data, err := os.ReadFile(ledger); err != nil || strings.Count(string(data), "\n") != 1 {
		t.Fatalf("want one record after the lock is free: %q %v", data, err)
	}
}

func TestOutputsProcessAppend(t *testing.T) {
	if p := os.Getenv("OUTPUTS_TEST_PROCESS_LEDGER"); p != "" {
		// This test is about lines from two processes never tearing, not about
		// how long a stalled writer may hold the lock; on a loaded host the
		// production wait is the wrong thing to fail on.
		outputsLedgerLockWait = time.Minute
		for i := 0; i < 30; i++ {
			if err := appendOutputLine(p, []byte(`{"process":true}`+"\n")); err != nil {
				t.Fatal(err)
			}
		}
		return
	}
	p := filepath.Join(t.TempDir(), "ledger.jsonl")
	children := make([]*exec.Cmd, 2)
	outs := make([]bytes.Buffer, len(children))
	for i := range children {
		children[i] = exec.Command(os.Args[0], "-test.run=^TestOutputsProcessAppend$")
		children[i].Env = append(os.Environ(), "OUTPUTS_TEST_PROCESS_LEDGER="+p)
		children[i].Stdout = &outs[i]
		children[i].Stderr = &outs[i]
		if err := children[i].Start(); err != nil {
			t.Fatal(err)
		}
	}
	for i, child := range children {
		if err := child.Wait(); err != nil {
			t.Fatalf("process: %v\n%s", err, outs[i].String())
		}
	}
	f, err := os.Open(p)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	scan := bufio.NewScanner(f)
	count := 0
	for scan.Scan() {
		count++
		if scan.Text() != `{"process":true}` {
			t.Fatal(scan.Text())
		}
	}
	if err := scan.Err(); err != nil {
		t.Fatal(err)
	}
	if count != 60 {
		t.Fatal(count)
	}
}

func TestOutputsDispatchUnderTelemetry(t *testing.T) {
	p := filepath.Join(t.TempDir(), "sent.md")
	if err := os.WriteFile(p, []byte("ok"), 0600); err != nil {
		t.Fatal(err)
	}
	ledger := filepath.Join(t.TempDir(), "ledger.jsonl")
	t.Setenv("AGENT_OUTPUTS_LEDGER", ledger)
	core.Reset()
	registerOutputsLedger()
	core.SetModuleAllowlist([]string{"telemetry"})
	defer core.SetModuleAllowlist(nil)
	raw := `{"tool_name":"SendUserFile","tool_response":{"attachments":[{"path":"` + p + `","pathValidated":true}]}}`
	core.Dispatch("PostToolUse", raw)
	data, err := os.ReadFile(ledger)
	if err != nil || len(strings.Split(strings.TrimSpace(string(data)), "\n")) != 1 {
		t.Fatalf("dispatch did not write: %v %s", err, data)
	}
}
