package core

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestFirstInSessionShowsALineOncePerSessionUntilItChanges(t *testing.T) {
	t.Setenv("HOOK_NOTICE_ONCE", t.TempDir())

	steps := []struct {
		session, text string
		want          bool
	}{
		{"s1", "next: #81", true},
		{"s1", "next: #81", false}, // the same line, the same session
		{"s2", "next: #81", true},  // another session has not seen it
		{"s1", "next: #81", false}, // s2 did not reset s1
		{"s1", "next: #79", true},  // the candidate changed
		{"s1", "next: #81", true},  // and changed back
	}
	for i, step := range steps {
		if got := FirstInSession("pm", step.session, step.text); got != step.want {
			t.Fatalf("step %d (%s, %q): got %v, want %v", i, step.session, step.text, got, step.want)
		}
	}
	if !FirstInSession("other-tag", "s1", "next: #81") {
		t.Fatal("tags are separate: another handler's identical text is still new")
	}
}

func TestFirstInSessionWithoutSessionAlwaysShows(t *testing.T) {
	t.Setenv("HOOK_NOTICE_ONCE", t.TempDir())
	for i := 0; i < 3; i++ {
		if !FirstInSession("pm", "", "next: #81") {
			t.Fatalf("call %d: with no session id there is nothing to key on, so the line shows", i)
		}
	}
}

func TestFirstInSessionForgetsSessionsLeftAlone(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOOK_NOTICE_ONCE", dir)
	FirstInSession("pm", "old", "line")
	FirstInSession("pm", "recent", "line")
	stale := time.Now().Add(-noticeOnceKeep - time.Hour)
	if err := os.Chtimes(filepath.Join(dir, "old.json"), stale, stale); err != nil {
		t.Fatal(err)
	}
	FirstInSession("pm", "new", "line") // a session's first record prunes
	if !FirstInSession("pm", "old", "line") {
		t.Fatal("a session untouched past the keep window should have been forgotten")
	}
	if FirstInSession("pm", "recent", "line") {
		t.Fatal("a recent session should still be remembered")
	}
}

func TestFirstInSessionKeepsEachSessionsRecordApart(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOOK_NOTICE_ONCE", dir)
	FirstInSession("pm", "s1", "line")
	FirstInSession("pm", "s2", "line")
	for _, name := range []string{"s1.json", "s2.json"} {
		if _, err := os.Stat(filepath.Join(dir, name)); err != nil {
			t.Fatalf("each session writes its own record: %v", err)
		}
	}
}

func TestFirstInSessionRejectsAPathAsSessionID(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOOK_NOTICE_ONCE", dir)
	for i := 0; i < 2; i++ {
		if !FirstInSession("pm", "../escape", "line") {
			t.Fatal("an id that is a path is not keyed on: the line shows")
		}
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(dir), "escape.json")); err == nil {
		t.Fatal("nothing may be written outside the record directory")
	}
}

func TestFirstInSessionTellsANewTagFromOneAlreadyShown(t *testing.T) {
	t.Setenv("HOOK_NOTICE_ONCE", t.TempDir())
	FirstInSession("pm", "s1", "line")
	if !FirstInSession("other", "s1", "") {
		t.Fatal("a tag this session never showed is new, even with empty text")
	}
	if FirstInSession("other", "s1", "") {
		t.Fatal("the same empty text again is not new")
	}
}
