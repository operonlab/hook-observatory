package handlers

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func pmStopState(next float64) map[string]any {
	return map[string]any{
		"updated_at":  time.Now().UTC().Format(time.RFC3339),
		"in_progress": []any{},
		"ready":       []any{next},
		"issues": []any{
			map[string]any{"number": float64(81), "title": "auto-survey quizzes"},
			map[string]any{"number": float64(79), "title": "verify marker shared"},
		},
	}
}

func TestPMStopNamesTheNextIssueOncePerSession(t *testing.T) {
	t.Setenv("HOOK_NOTICE_ONCE", t.TempDir())

	first := pmOnStop(pmStopState(81), "s1")
	if !strings.Contains(first.Message, "#81") {
		t.Fatalf("first Stop should name #81, got %q", first.Message)
	}
	if again := pmOnStop(pmStopState(81), "s1"); again.Message != "" {
		t.Fatalf("the same candidate in the same session should stay quiet, got %q", again.Message)
	}
	if changed := pmOnStop(pmStopState(79), "s1"); !strings.Contains(changed.Message, "#79") {
		t.Fatalf("a new candidate should be named, got %q", changed.Message)
	}
	if other := pmOnStop(pmStopState(79), "s2"); !strings.Contains(other.Message, "#79") {
		t.Fatalf("another session should see it once, got %q", other.Message)
	}
}

func TestPMStopQuietWhileAnIssueIsInProgress(t *testing.T) {
	t.Setenv("HOOK_NOTICE_ONCE", t.TempDir())
	state := pmStopState(81)
	state["in_progress"] = []any{float64(79)}
	if got := pmOnStop(state, "s1"); got.Message != "" {
		t.Fatalf("an issue in progress needs no nudge, got %q", got.Message)
	}
}

func TestPMStopNamesTheCandidateAgainAfterItWasGone(t *testing.T) {
	t.Setenv("HOOK_NOTICE_ONCE", t.TempDir())
	if got := pmOnStop(pmStopState(81), "s1"); !strings.Contains(got.Message, "#81") {
		t.Fatalf("first Stop should name #81, got %q", got.Message)
	}
	busy := pmStopState(81)
	busy["in_progress"] = []any{float64(79)}
	if got := pmOnStop(busy, "s1"); got.Message != "" {
		t.Fatalf("quiet while an issue is in progress, got %q", got.Message)
	}
	if got := pmOnStop(pmStopState(81), "s1"); !strings.Contains(got.Message, "#81") {
		t.Fatalf("#81 is the candidate again after the work finished: name it, got %q", got.Message)
	}
}

func TestPMStopKeepsItsRecordWhenTheStateCannotBeRead(t *testing.T) {
	t.Setenv("HOOK_NOTICE_ONCE", t.TempDir())
	if got := pmOnStop(pmStopState(81), "s1"); !strings.Contains(got.Message, "#81") {
		t.Fatalf("first Stop should name #81, got %q", got.Message)
	}
	if got := pmOnStop(nil, "s1"); got.Message != "" {
		t.Fatalf("an unreadable state says nothing, got %q", got.Message)
	}
	if got := pmOnStop(pmStopState(81), "s1"); got.Message != "" {
		t.Fatalf("a read that failed is not the candidate going away: stay quiet, got %q", got.Message)
	}
}

func TestPMSessionStartKeepsTheLastStateWhenTheListingFails(t *testing.T) {
	origState, origRun := pmStateFile, pmRunGH
	t.Cleanup(func() { pmStateFile, pmRunGH = origState, origRun })
	pmStateFile = filepath.Join(t.TempDir(), "state.json")
	pmSaveState(pmStopState(81))

	for _, failing := range []func([]string) (string, error){
		func([]string) (string, error) { return "", errors.New("gh: not logged in") },
		func([]string) (string, error) { return "not json", nil },
	} {
		pmRunGH = failing
		said := pmSessionStart("owner/repo")
		if ready, _ := pmLoadState()["ready"].([]any); len(ready) != 1 {
			t.Fatalf("a failed listing must leave the last state, got ready=%v", ready)
		}
		if !strings.Contains(said.Message, "查不到") || !strings.Contains(said.Message, "沿用") {
			t.Fatalf("the failure is said out loud, with what Stop goes on: %q", said.Message)
		}
	}

	pmRunGH = func([]string) (string, error) { return "[]", nil }
	pmSessionStart("owner/repo")
	if ready, _ := pmLoadState()["ready"].([]any); len(ready) != 0 {
		t.Fatalf("no open issues is a real answer: clear the state, got ready=%v", ready)
	}
	if _, err := os.Stat(pmStateFile); err != nil {
		t.Fatal(err)
	}
}

func TestPMStopIgnoresAListTooOldOrOfUnknownAge(t *testing.T) {
	t.Setenv("HOOK_NOTICE_ONCE", t.TempDir())
	old := pmStopState(81)
	old["updated_at"] = time.Now().Add(-pmStateMaxAge - time.Hour).UTC().Format(time.RFC3339)
	if got := pmOnStop(old, "s1"); got.Message != "" {
		t.Fatalf("a list older than a day may name a closed issue: stay quiet, got %q", got.Message)
	}
	unknown := pmStopState(81)
	delete(unknown, "updated_at")
	if got := pmOnStop(unknown, "s1"); got.Message != "" {
		t.Fatalf("a list of unknown age is not trusted either, got %q", got.Message)
	}
	if got := pmOnStop(pmStopState(81), "s1"); !strings.Contains(got.Message, "#81") {
		t.Fatalf("a fresh list names the candidate, got %q", got.Message)
	}
	if !strings.Contains(pmListingFailedNotice(old, time.Now()).Message, "太舊") {
		t.Fatal("the failure notice says the kept list is too old")
	}
}
