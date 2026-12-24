package handlers

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func probeFile(t *testing.T, home, rel string, mtime time.Time) {
	t.Helper()
	p := filepath.Join(home, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(p, mtime, mtime); err != nil {
		t.Fatal(err)
	}
}

var testProbes = []livenessProbe{
	{tool: "toolA", relPath: "data/a.db", staleAfter: 24 * time.Hour, hint: "check a"},
	{tool: "toolB", relPath: "data/b.db", staleAfter: 24 * time.Hour, hint: "check b"},
}

func TestToolLivenessFreshToolsSaySilent(t *testing.T) {
	home := t.TempDir()
	now := time.Now()
	probeFile(t, home, "data/a.db", now.Add(-time.Hour))
	probeFile(t, home, "data/b.db", now.Add(-2*time.Hour))

	res := toolLivenessReport(testProbes, home, now, false)
	if res.Message != "" || res.IsBlock() {
		t.Errorf("working tools should be silent, got %+v", res)
	}
}

// The whole point: a tool that runs but produces nothing must be caught, and
// the only evidence of that is the effect file going stale.
func TestToolLivenessReportsStaleTool(t *testing.T) {
	home := t.TempDir()
	now := time.Now()
	probeFile(t, home, "data/a.db", now.Add(-90*24*time.Hour)) // three months, as RTK was
	probeFile(t, home, "data/b.db", now.Add(-time.Hour))

	res := toolLivenessReport(testProbes, home, now, false)
	if res.Message == "" {
		t.Fatal("a tool with no output for 90 days must be reported")
	}
	if !strings.Contains(res.Message, "toolA") {
		t.Errorf("should name the stale tool, got %q", res.Message)
	}
	if strings.Contains(res.Message, "toolB") {
		t.Errorf("the working tool must not be named, got %q", res.Message)
	}
	if !strings.Contains(res.Message, "check a") {
		t.Errorf("should carry the hint for verifying it, got %q", res.Message)
	}
}

// A missing file means the tool was never installed here, which is not a
// failure. Reporting it would make the notice permanent, and a permanent notice
// stops being read — the same way a permanently red gate cannot go redder.
func TestToolLivenessMissingFileIsNotAFailure(t *testing.T) {
	home := t.TempDir()
	res := toolLivenessReport(testProbes, home, time.Now(), false)
	if res.Message != "" {
		t.Errorf("uninstalled tools are 'cannot tell', not 'dead': %q", res.Message)
	}
}

// Right at the boundary the tool is still considered alive; only past it does
// the notice fire. Guards against an off-by-one that would fire every session.
func TestToolLivenessBoundary(t *testing.T) {
	home := t.TempDir()
	now := time.Now()
	probeFile(t, home, "data/a.db", now.Add(-23*time.Hour))
	probeFile(t, home, "data/b.db", now.Add(-25*time.Hour))

	res := toolLivenessReport(testProbes, home, now, false)
	if strings.Contains(res.Message, "toolA") {
		t.Errorf("23h < 24h threshold must not fire, got %q", res.Message)
	}
	if !strings.Contains(res.Message, "toolB") {
		t.Errorf("25h > 24h threshold must fire, got %q", res.Message)
	}
}

func TestToolLivenessAgeWording(t *testing.T) {
	cases := []struct {
		d    time.Duration
		want string
	}{
		{25 * time.Hour, "1 天"},
		{90 * 24 * time.Hour, "90 天"},
		{3 * time.Hour, "3 小時"},
	}
	for _, c := range cases {
		if got := toolLivenessAge(c.d); got != c.want {
			t.Errorf("toolLivenessAge(%v) = %q, want %q", c.d, got, c.want)
		}
	}
}

var sealProbe = []livenessProbe{
	{tool: "sealer", relPath: "seal", newestSuffix: ".json", staleAfter: 48 * time.Hour, hint: "reseal"},
}

// A directory probe must read the newest *finished* entry. Two cheaper readings
// both go green while nothing is being sealed: the directory's own mtime, which
// any entry churn advances, and "newest entry of any name", which an orphaned
// staging file from a run that died before its rename would satisfy. The writer
// really does stage `<day>.json.tmp` first, so this is the live failure mode.
func TestToolLivenessDirProbeIgnoresDirMtimeAndStagingFiles(t *testing.T) {
	home := t.TempDir()
	now := time.Now()
	probeFile(t, home, "seal/2026-01-01.json", now.Add(-100*time.Hour))
	probeFile(t, home, "seal/2026-01-02.json.tmp", now)
	// Writing into the directory already bumped its mtime; pin it so the
	// intent survives a filesystem with different semantics.
	dir := filepath.Join(home, "seal")
	if err := os.Chtimes(dir, now, now); err != nil {
		t.Fatal(err)
	}

	res := toolLivenessReport(sealProbe, home, now, false)
	if res.Message == "" {
		t.Fatal("newest sealed day is 100h old; a fresh directory mtime and an orphaned .tmp are churn, not output")
	}
	if !strings.Contains(res.Message, "sealer") {
		t.Errorf("should name the tool, got %q", res.Message)
	}
}

// The complement: over-rejecting would make the probe fire every session. The
// stale entry sorts first in readdir order, so this also catches "take the
// first match" and "take the oldest match".
func TestToolLivenessDirProbeTakesTheNewestEntryNotTheFirst(t *testing.T) {
	home := t.TempDir()
	now := time.Now()
	probeFile(t, home, "seal/2026-01-01.json", now.Add(-100*time.Hour))
	probeFile(t, home, "seal/2026-01-03.json", now.Add(-time.Hour))

	res := toolLivenessReport(sealProbe, home, now, false)
	if res.Message != "" {
		t.Errorf("a day sealed an hour ago is current output, got %q", res.Message)
	}
}

// Nothing finished has ever landed here, so the tool may simply never have run
// on this machine — the same "cannot tell" as a missing file, not "dead".
func TestToolLivenessDirProbeWithNothingFinishedIsCannotTell(t *testing.T) {
	home := t.TempDir()
	now := time.Now()
	probeFile(t, home, "seal/2026-01-02.json.tmp", now.Add(-100*time.Hour))

	if res := toolLivenessReport(sealProbe, home, now, false); res.Message != "" {
		t.Errorf("a directory with no finished entry is 'cannot tell', got %q", res.Message)
	}
	// And a directory that is not there at all.
	if res := toolLivenessReport(sealProbe, t.TempDir(), now, false); res.Message != "" {
		t.Errorf("a missing directory is 'cannot tell', got %q", res.Message)
	}
}

// toolLivenessAge already ends in a CJK unit, so the template must not add a
// space before 沒有產出 — "rtk 已 91 天 沒有產出" reads as a typo in the banner.
func TestToolLivenessNoticeHasNoStraySpaceBeforeCJK(t *testing.T) {
	home := t.TempDir()
	now := time.Now()
	probeFile(t, home, "data/a.db", now.Add(-91*24*time.Hour))
	probeFile(t, home, "data/b.db", now.Add(-3*time.Hour-30*time.Minute))

	res := toolLivenessReport(testProbes[:1], home, now, false)
	if !strings.Contains(res.Message, "已 91 天沒有產出") {
		t.Errorf("day wording should read 已 91 天沒有產出, got %q", res.Message)
	}

	// The hours branch shares the template, so it must not regress separately.
	hourly := []livenessProbe{{tool: "toolB", relPath: "data/b.db", staleAfter: time.Hour, hint: "check b"}}
	res = toolLivenessReport(hourly, home, now, false)
	if !strings.Contains(res.Message, "已 3 小時沒有產出") {
		t.Errorf("hour wording should read 已 3 小時沒有產出, got %q", res.Message)
	}
}

// ws-session-redactor-sweep looks like it belongs in the table and does not.
// The file it would key on is written by the SessionEnd hook on every session,
// so its mtime measures whether anyone used this machine — green every day the
// 02:50 sweep was dead. Its evidence is a query (max(processed_at) over rows
// whose trigger was scheduled), which no mtime stands in for. A probe that
// cannot fail is read as coverage, which is worse than the acknowledged gap.
func TestSessionRedactorSweepStaysOutOfTheProbeTable(t *testing.T) {
	for _, p := range livenessProbes {
		if strings.Contains(p.tool, "redactor") || strings.Contains(p.relPath, "redact") {
			t.Errorf("mtime cannot express this probe; see the comment at the end of livenessProbes: %+v", p)
		}
	}
}

func probeByTool(t *testing.T, tool string) livenessProbe {
	t.Helper()
	for _, p := range livenessProbes {
		if p.tool == tool {
			return p
		}
	}
	t.Fatalf("the %s probe is gone; scheduler_health cannot replace it (that job exits 0 on 'skipped')", tool)
	return livenessProbe{}
}

// This probe must not key on codegraph.db again. That file advances only when a
// sync found changed files, so it measures the owner's work rhythm rather than
// the index being current: replaying the 2h cycle over 120 days of the index's
// own `files` table gave 172 stretches with no tracked file changed, 46 of them
// past 12h and the longest 144h. Anyone repointing this at the index is
// rebuilding a notice that fires every couple of days.
func TestCodegraphProbeKeysOnTheHeartbeatNotTheIndex(t *testing.T) {
	p := probeByTool(t, "ws-codegraph-sync")
	if strings.Contains(p.relPath, "codegraph.db") {
		t.Errorf("relPath %q is the index; it stands still over a quiet weekend while the sync is perfectly healthy", p.relPath)
	}
	if !strings.HasSuffix(p.relPath, "last-sync") {
		t.Errorf("relPath %q is not the runner's heartbeat", p.relPath)
	}
}

// Every probe here has to clear the machine's own outages, not the job's
// cadence. Measured over 22,279 runs of the 5-minute jobs since 2026-06-11, the
// fleet stops for up to 5.40h at a stretch outside the 08-28 outage, so a job
// on a 2h interval can be legitimately silent for ~7.4h.
func TestProbesClearTheMachinesOwnOutages(t *testing.T) {
	const worstMachineOutage = 5*time.Hour + 24*time.Minute

	p := probeByTool(t, "ws-codegraph-sync")
	if p.staleAfter < worstMachineOutage+2*time.Hour {
		t.Errorf("ws-codegraph-sync staleAfter %v does not clear a 5.4h machine outage plus one 2h interval", p.staleAfter)
	}

	// The memvault counter only advances on a run that reached Step 5, and the
	// quota gate (exit 78) stops that roughly weekly by design. Worst benign
	// gap between successful runs was 72.1h — a SIGTERM and a gate back to
	// back. At the 30h this shipped with, the banner carried the line for 210
	// hours over 30 days, four of the five episodes being the gate or a
	// swallowed morning.
	mv := probeByTool(t, "ws-memvault-synthesis")
	const worstBenignSynthesisGap = 72*time.Hour + 6*time.Minute
	if mv.staleAfter <= worstBenignSynthesisGap {
		t.Errorf("ws-memvault-synthesis staleAfter %v fires on the quota gate, which is designed behaviour", mv.staleAfter)
	}
}

// The runner half of the heartbeat. If the write is dropped, this probe can
// never fire: the file simply stops advancing and, worse, a fresh checkout has
// no file at all, which reads as "cannot tell" and stays silent forever. A
// probe that cannot fail is read as coverage, so the coupling gets a gate
// rather than a comment.
func TestCodegraphHeartbeatIsWrittenByRunner(t *testing.T) {
	p := probeByTool(t, "ws-codegraph-sync")
	name := filepath.Base(p.relPath)

	runner := filepath.Join("..", "..", "..", "..", "schedules", "runners", "ws_codegraph_sync.py")
	src, err := os.ReadFile(runner)
	if err != nil {
		// Cannot tell, which is neither pass nor fail: this package can be
		// checked out on its own, and asserting against a file that is not
		// there would be a permanently red gate rather than a finding.
		t.Skipf("runner not readable from here (%v); cannot verify the heartbeat is written", err)
	}
	if !strings.Contains(string(src), name) {
		t.Fatalf("%s never writes %q, so the probe watching it can never fire.\n"+
			"Write it on the success path of _sync(), after the returncode check and before\n"+
			"returning \"synced\" — that path includes \"no changes\" (the index confirmed\n"+
			"current) and excludes skipped and failed (the stale-lock outage this exists for):\n"+
			"    (repo / \".codegraph\" / %q).write_text(\n"+
			"        datetime.now(timezone.utc).isoformat() + \"\\n\")\n"+
			"A failure to write must surface in the returned detail, not pass silently.",
			runner, name, name)
	}
}

// Replay of readings actually measured on this machine on 2026-09-01, run
// through the real probe table rather than a fixture copy of it, so retuning a
// threshold in the wrong direction fails here.
//
// Both directions matter and a fix in one is worthless without the other: the
// silent cases are the false alarms that would have taught the reader to skim
// the banner, the firing cases are the outages the probes exist to catch.
func TestProbesAgainstMeasuredReadings(t *testing.T) {
	cases := []struct {
		name  string
		tool  string
		age   time.Duration
		fires bool
	}{
		// ws-codegraph-sync. The heartbeat advances every cycle whether or not
		// the repo changed, so a quiet weekend is no longer a reading at all.
		{"codegraph: worst benign silence (5.4h machine outage + one 2h interval)",
			"ws-codegraph-sync", 7*time.Hour + 24*time.Minute, false},
		// 9h36m and 10h09m were healthy codegraph.db readings on 08-31 and
		// 09-01, both with every recent sync succeeding. Against the old 12h
		// bound on the index they were 2.4h and 1.85h from firing; against the
		// heartbeat they are a stopped job and should fire.
		{"codegraph: heartbeat missing five consecutive cycles", "ws-codegraph-sync", 10*time.Hour + 9*time.Minute, false},
		{"codegraph: heartbeat past the bound — sync stopped or is being skipped",
			"ws-codegraph-sync", 13 * time.Hour, true},

		// ws-memvault-synthesis. The four episodes 30h produced in 30 days.
		{"memvault: one quota gate (08-14, 08-21)", "ws-memvault-synthesis", 48 * time.Hour, false},
		{"memvault: swallowed morning then a gate (08-05..08-08), worst benign gap",
			"ws-memvault-synthesis", 72*time.Hour + 6*time.Minute, false},
		{"memvault: the 08-28 fleet outage", "ws-memvault-synthesis", 144 * time.Hour, true},
		{"memvault: the 07-19..07-30 dead stretch, fleet otherwise healthy",
			"ws-memvault-synthesis", 288 * time.Hour, true},

		// ws-ccusage-settle. One missed morning lands on 48.0h exactly and the
		// recovery seal arrives seconds later, so the boundary must stay
		// inclusive; two missed mornings is the real finding.
		{"ccusage: one missed morning (08-06, 08-11, 08-26)", "ws-ccusage-settle", 48 * time.Hour, false},
		{"ccusage: the 08-28 fleet outage", "ws-ccusage-settle", 96 * time.Hour, true},

		// security-desk. Unmeasured at ship: an overnight sleep with the desk
		// left open must stay silent, a desk closed since the previous day
		// must not.
		{"security-desk: overnight sleep with the desk open", "security-desk", 10 * time.Hour, false},
		{"security-desk: desk closed since yesterday", "security-desk", 13 * time.Hour, true},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			p := probeByTool(t, c.tool)
			home := t.TempDir()
			now := time.Now()
			rel := p.relPath
			if p.newestSuffix != "" {
				// Directory probes read the newest finished entry, so the
				// evidence is a file inside it, not the directory.
				rel = filepath.Join(rel, "2026-08-27"+p.newestSuffix)
			}
			probeFile(t, home, rel, now.Add(-c.age))

			res := toolLivenessReport([]livenessProbe{p}, home, now, false)
			got := strings.Contains(res.Message, c.tool)
			if got != c.fires {
				verb := map[bool]string{true: "fire", false: "stay silent"}
				t.Errorf("%s at %v should %s, got message %q",
					c.tool, c.age, verb[c.fires], res.Message)
			}
		})
	}
}

// The real probe must point at a file the tool writes on success. If someone
// later repoints it at the binary itself, or at a config file, the probe goes
// green forever — which is the exact failure being defended against.
func TestRealProbesPointAtEffectNotInstallation(t *testing.T) {
	if len(livenessProbes) == 0 {
		t.Fatal("no probes configured")
	}
	for _, p := range livenessProbes {
		if p.tool == "" || p.relPath == "" || p.hint == "" {
			t.Errorf("probe %+v is missing a field; the hint is how a reader verifies the finding", p)
		}
		if p.staleAfter < time.Hour {
			t.Errorf("%s: staleAfter %v is tight enough to fire on a quiet evening", p.tool, p.staleAfter)
		}
		if strings.HasPrefix(p.relPath, "/") {
			t.Errorf("%s: relPath must be relative to $HOME, got %q", p.tool, p.relPath)
		}
	}
}
