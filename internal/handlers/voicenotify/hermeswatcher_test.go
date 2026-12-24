package voicenotify

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

var errStub = errors.New("stub sqlite error")

// stubHermesSQLite swaps hermesSQLite for the duration of a test so no test ever
// shells out to /usr/bin/sqlite3.
func stubHermesSQLite(t *testing.T, fn func(dbPath, query string) (string, error)) {
	t.Helper()
	prev := hermesSQLite
	hermesSQLite = fn
	t.Cleanup(func() { hermesSQLite = prev })
}

func TestHermesBusyPath_UsesTail8(t *testing.T) {
	dir := withTempRegistry(t)
	// Both real session_id shapes: CLI "YYYYMMDD_HHMMSS_hash" and acp UUID.
	cases := map[string]string{
		"20260414_140542_c0a18d":               "2_c0a18d",
		"9b351d2e-250f-4602-88b0-d6a0bc48becc": "bc48becc",
	}
	for sid, want8 := range cases {
		got := hermesBusyPath(sid)
		wantPath := filepath.Join(dir, "hermes-"+want8+".json")
		if got != wantPath {
			t.Errorf("hermesBusyPath(%q) = %q, want %q", sid, got, wantPath)
		}
	}
}

func TestParseHermesRows(t *testing.T) {
	out := "144|20260707_101010_abcdef|user|\n" +
		"145|20260707_101010_abcdef|assistant|tool_calls\n" +
		"146|20260707_101010_abcdef|tool|\n" +
		"147|20260707_101010_abcdef|assistant|stop\n" +
		"garbage-line-no-pipes\n" +
		"xyz|s|user|\n" + // non-numeric id → skipped
		"\n"
	rows := parseHermesRows(out)
	if len(rows) != 4 {
		t.Fatalf("got %d rows, want 4: %+v", len(rows), rows)
	}
	if rows[0].id != 144 || rows[0].role != "user" || rows[0].finishReason != "" {
		t.Errorf("row0 = %+v", rows[0])
	}
	if rows[1].role != "assistant" || rows[1].finishReason != "tool_calls" {
		t.Errorf("row1 = %+v", rows[1])
	}
	if rows[2].role != "tool" {
		t.Errorf("row2 = %+v", rows[2])
	}
	if rows[3].role != "assistant" || rows[3].finishReason != "stop" {
		t.Errorf("row3 = %+v", rows[3])
	}
}

func TestHermesMaxID(t *testing.T) {
	t.Run("value", func(t *testing.T) {
		stubHermesSQLite(t, func(_, q string) (string, error) {
			if !strings.Contains(q, "MAX(id)") {
				t.Errorf("unexpected baseline query %q", q)
			}
			return "143\n", nil
		})
		n, err := hermesMaxID("db")
		if err != nil || n != 143 {
			t.Errorf("got (%d,%v), want (143,nil)", n, err)
		}
	})
	t.Run("empty table", func(t *testing.T) {
		stubHermesSQLite(t, func(_, _ string) (string, error) { return "0\n", nil })
		n, err := hermesMaxID("db")
		if err != nil || n != 0 {
			t.Errorf("got (%d,%v), want (0,nil)", n, err)
		}
	})
	t.Run("query error propagates", func(t *testing.T) {
		stubHermesSQLite(t, func(_, _ string) (string, error) { return "", errStub })
		if _, err := hermesMaxID("db"); err == nil {
			t.Error("want error propagated so no bogus baseline is taken")
		}
	})
}

func TestHermesFetchRows_FiltersAfterID(t *testing.T) {
	var gotQ string
	stubHermesSQLite(t, func(_, q string) (string, error) {
		gotQ = q
		return "144|s|user|\n", nil
	})
	rows := hermesFetchRows("db", 143)
	if !strings.Contains(gotQ, "id > 143") {
		t.Errorf("fetch query %q missing the `id > 143` baseline filter", gotQ)
	}
	if len(rows) != 1 || rows[0].id != 144 {
		t.Errorf("rows = %+v", rows)
	}
}

func TestApplyHermesRow_StateMachine(t *testing.T) {
	tests := []struct {
		name         string
		role         string
		finishReason string
		preBusy      bool // seed a busy entry first (to observe deletion)
		wantBusy     bool // expected file presence after apply
	}{
		{"user starts turn", "user", "", false, true},
		{"assistant stop ends turn", "assistant", "stop", true, false},
		{"tool keeps busy", "tool", "", false, true},
		{"assistant tool_calls keeps busy", "assistant", "tool_calls", false, true},
		{"assistant null keeps busy", "assistant", "", false, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			withTempRegistry(t)
			sid := "20260707_101010_abcdef"
			path := hermesBusyPath(sid)
			if tc.preBusy {
				writeLogBusy(path, cliHermes, sid)
			}
			applyHermesRow(hermesRow{id: 1, sessionID: sid, role: tc.role, finishReason: tc.finishReason})
			_, err := os.Stat(path)
			if exists := err == nil; exists != tc.wantBusy {
				t.Errorf("busy file exists=%v, want %v", exists, tc.wantBusy)
			}
		})
	}
}

func TestApplyHermesRow_EmptySessionIsNoop(t *testing.T) {
	dir := withTempRegistry(t)
	applyHermesRow(hermesRow{id: 1, sessionID: "", role: "user"})
	if entries, _ := os.ReadDir(dir); len(entries) != 0 {
		t.Errorf("empty session_id must be a no-op, wrote %d files", len(entries))
	}
}

func TestApplyHermesRow_MultiSessionIndependent(t *testing.T) {
	withTempRegistry(t)
	// Same day AND same second, different hash — first-8 (the date) would collide;
	// tail8 keeps them distinct. Guards the "多 session 併行各自獨立" requirement
	// against the real CLI session_id format.
	a := "20260707_101010_aaaaaa"
	b := "20260707_101010_bbbbbb"
	pa, pb := hermesBusyPath(a), hermesBusyPath(b)
	if pa == pb {
		t.Fatalf("same-second sessions collided on %s — tail8 not discriminating", pa)
	}

	applyHermesRow(hermesRow{id: 1, sessionID: a, role: "user"})
	applyHermesRow(hermesRow{id: 2, sessionID: b, role: "user"})
	for _, p := range []string{pa, pb} {
		if _, err := os.Stat(p); err != nil {
			t.Fatalf("session busy entry missing: %s (%v)", p, err)
		}
	}

	// Ending session a must not touch session b.
	applyHermesRow(hermesRow{id: 3, sessionID: a, role: "assistant", finishReason: "stop"})
	if _, err := os.Stat(pa); !os.IsNotExist(err) {
		t.Errorf("session a should have ended (file removed), stat err=%v", err)
	}
	if _, err := os.Stat(pb); err != nil {
		t.Errorf("session b should still be busy, err=%v", err)
	}
}

// TestHermesPoller_ColdStartNoReplay proves the poller takes a MAX(id) baseline
// on the first step, writes nothing for pre-baseline history, and thereafter
// only fetches rows with id > baseline.
func TestHermesPoller_ColdStartNoReplay(t *testing.T) {
	dir := withTempRegistry(t)
	db := filepath.Join(t.TempDir(), "state.db")
	if err := os.WriteFile(db, []byte("x"), 0o644); err != nil { // real file → os.Stat passes
		t.Fatal(err)
	}

	var queries []string
	stubHermesSQLite(t, func(_, q string) (string, error) {
		queries = append(queries, q)
		if strings.Contains(q, "MAX(id)") {
			return "143\n", nil // weeks of history sit at id ≤ 143
		}
		return "144|sess-new|user|\n", nil // one genuinely new row
	})

	p := &hermesPoller{dbPath: db, lastID: -1}

	p.step() // baseline only
	if p.lastID != 143 {
		t.Fatalf("baseline lastID = %d, want 143", p.lastID)
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 0 {
		t.Fatalf("cold start replayed history: wrote %d files, want 0", len(entries))
	}

	p.step() // now follow new rows
	lastQ := queries[len(queries)-1]
	if !strings.Contains(lastQ, "id > 143") {
		t.Fatalf("post-baseline fetch missing filter: %q", lastQ)
	}
	if _, err := os.Stat(hermesBusyPath("sess-new")); err != nil {
		t.Fatalf("new user row should create a busy entry: %v", err)
	}
	if p.lastID != 144 {
		t.Fatalf("lastID should advance to 144, got %d", p.lastID)
	}
}

func TestHermesPoller_DBAbsentSilentSkip(t *testing.T) {
	withTempRegistry(t)
	called := false
	stubHermesSQLite(t, func(_, _ string) (string, error) {
		called = true
		return "", nil
	})
	p := &hermesPoller{dbPath: filepath.Join(t.TempDir(), "nope.db"), lastID: -1}
	p.step()
	if called {
		t.Error("sqlite must not be invoked when state.db is absent")
	}
	if p.lastID != -1 {
		t.Errorf("lastID should stay -1 (no baseline) when DB absent, got %d", p.lastID)
	}
}

func TestHermesPoller_BaselineErrorNeverReplays(t *testing.T) {
	withTempRegistry(t)
	db := filepath.Join(t.TempDir(), "state.db")
	if err := os.WriteFile(db, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	stubHermesSQLite(t, func(_, _ string) (string, error) { return "", errStub })

	p := &hermesPoller{dbPath: db, lastID: -1}
	p.step()
	if p.lastID != -1 {
		t.Errorf("a failed baseline query must leave lastID=-1, got %d", p.lastID)
	}
}
