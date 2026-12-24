// Package handlers — tool_liveness.go
// SessionStart handler.
//
// Reports installed tools that have stopped doing anything.
//
// The failure this exists for is not "the tool crashed" — a crash is loud. It
// is the tool that runs, returns cleanly, and produces no effect. RTK's rewrite
// handler was invoked 13,465 times over three months while dropping every
// rewrite it produced, because it read a four-value exit protocol as
// success/failure. Every existing signal was green throughout: the binary was
// installed, the handler was registered, the hook fired, timings were recorded.
//
// So the probe has to be an *effect*, not an execution. Counting invocations
// would have reported that outage as perfectly healthy 13,465 times.
package handlers

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/joneshong/hook-observatory/internal/core"
)

func init() {
	core.Register("SessionStart", core.Entry{
		Matcher:    "",
		Handler:    toolLivenessHandle,
		Critical:   false,
		ModuleName: "maintenance",
		ClaudeOnly: true,
	})
}

// livenessProbe watches a file that only advances when the tool actually did
// its job — not when it merely ran.
type livenessProbe struct {
	tool string
	// relPath is under $HOME. It must be written by the tool's *successful
	// effect*; a file touched on startup, or on every invocation regardless of
	// outcome, is exactly the green-while-broken signal this handler exists to
	// replace.
	relPath string
	// newestSuffix marks relPath as a *directory* whose evidence is the newest
	// entry ending in this suffix, rather than a single file.
	//
	// The directory's own mtime will not do. It advances on any entry churn,
	// and these writers stage a `<name>.tmp` before renaming it into place, so
	// a run that died between the write and the rename would leave the
	// directory looking freshly productive with nothing finished in it.
	// Filtering to the completed suffix is what keeps this an effect.
	newestSuffix string
	// staleAfter is generous on purpose. This fires at session start, so the
	// reading always describes earlier sessions; a tight bound would cry wolf
	// after a quiet evening and train you to skim the banner.
	//
	// Size it against the *measured* worst benign silence, never against the
	// job's cadence. Two facts about this machine set the floor for every
	// probe here, both measured on 2026-09-01 over the scheduler ledger:
	//
	//   - It stops running the fleet for up to 5.4h at a stretch. The 5-minute
	//     jobs (ws-capture-watchdog, ws-log-guardian, 22,279 runs since 06-11)
	//     show exactly four gaps over 30 minutes outside the 08-28..08-31
	//     outage — 5.40h, 5.30h, 5.27h, 3.65h — each one an overnight window
	//     starting near 20:00Z. So any periodic job can legitimately go
	//     (5.4h + one interval) without producing anything.
	//   - That window swallows whichever runs are scheduled inside it, which
	//     is why single missed mornings recur in otherwise healthy weeks.
	//
	// A threshold set to an exact multiple of the cadence lands on top of the
	// "one missed run" case rather than clear of it. Leave real headroom.
	staleAfter time.Duration
	hint       string
}

// Add a probe here when a tool can fail without saying so. Two questions first:
//
//  1. Does the file advance only when the tool succeeded? If it also advances
//     on a no-op, the probe is decorative.
//  2. Is anything else already watching, and can it actually see this failure?
//     Overlap is only redundant when the other watcher can see it. An earlier
//     draft left codegraph's index out because its sync job exits non-zero when
//     it fails and scheduler_health reports that — which was wrong in the one
//     case that matters. See the ws-codegraph-sync probe below.
var livenessProbes = []livenessProbe{
	{
		tool: "rtk",
		// Written on every filtered command. Verified 2026-08-31: two runs a
		// second apart advanced the mtime, so the file tracks work done rather
		// than the binary merely existing.
		relPath:    "Library/Application Support/rtk/history.db",
		staleAfter: 24 * time.Hour,
		hint:       "rtk rewrite 'ls -la' 應回 rtk ls -la（exit 0 或 3）",
	},
	{
		tool: "ws-ccusage-settle",
		// One immutable <YYYY-MM-DD>.json per sealed day, renamed into place
		// only after its payload is written, and a day already sealed is left
		// untouched by every later run. So the newest .json is the last day
		// this actually froze, which is the effect and not the attempt.
		// Verified 2026-09-01: 202 entries, every one matching that name shape,
		// none rewritten after its first seal.
		relPath:      "Library/Application Support/ccusage-bridge/settlements",
		newestSuffix: ".json",
		// Seals T-2 at 06:10 daily. Two days, so one missed morning — or the
		// deliberate two-day settlement lag — is not yet news.
		//
		// Checked 2026-09-01 rather than assumed, because 48h is exactly twice
		// the cadence and a missed morning therefore lands on the threshold
		// instead of under it. It survives on timing: the machine's overnight
		// outage swallowed the 22:10Z seal on 08-06, 08-11 and 08-26, and each
		// time the gap came to 48.0h with the recovery seal landing ~25s after
		// the boundary. Replaying steady state (from 08-12, once the 08-07 and
		// 08-12 backfills stop dominating) at 15-minute resolution: one
		// episode, the real 08-28 outage. Zero false alarms, so this is left
		// alone — but the margin is seconds of launchd jitter, not hours. If it
		// ever does fire on a single missed morning, widen it to 60h (2.5x the
		// cadence); do not read that firing as the pipeline being broken.
		staleAfter: 48 * time.Hour,
		hint:       "ccusage-settle settle --force --since <最後一個已封存日的隔天>",
	},
	{
		tool: "ws-memvault-synthesis",
		// Step 5/5, and the last statement of the pipeline: a run that dies
		// part-way, is SIGTERMed, or is turned away by the quota gate never
		// reaches the reset. Verified 2026-09-01: the file's mtime matched the
		// log's "Triple counter reset to 0" line to the second, and its bytes
		// ("0\n") are the ones Step 5 writes.
		//
		// Ceiling: this is not the counter's only writer. §12.5 of
		// mcp/memvault/scripts/extract_triples.py *increments* it after every
		// session-end extraction, which would hold the mtime fresh while
		// synthesis stayed dead. That writer has been silent since 2026-06-12
		// — its own extract-triples.log has not grown since — so today the
		// mtime is synthesis alone. Revive extraction and this probe turns
		// decorative: repoint it at something only Step 5 touches before then.
		relPath: ".memvault-triple-counter",
		// 84h, not the 30h this shipped with. The counter advances only on a
		// run that reached Step 5, and the ledger says a healthy week does not
		// always produce one: the quota gate turns synthesis away with exit 78
		// on a roughly weekly cadence (08-07, 08-14, 08-21, 08-27), and the
		// 20:00Z slot sits inside the machine's recurring overnight outage, so
		// it is also the run most often swallowed whole (08-06 SIGTERMed
		// mid-run, 08-11 never started).
		//
		// Replayed against the ledger's 59 successful runs at 15-minute
		// resolution, 30h would have put this line in the banner for 210 hours
		// over the last 30 days across five episodes, four of them purely the
		// gate or a swallowed morning: 42h from 08-07, then 18h each from
		// 08-12, 08-15 and 08-22. Worst benign gap between successful runs was
		// 72.1h (a SIGTERM and a gate back to back, 08-05 to 08-08).
		//
		// 84h clears that by half a day and keeps both real findings: the
		// 12-day dead stretch of 07-19..07-30 (one fail, five gated, six more
		// fails, while the fleet itself was running 660-690 jobs a day) and the
		// 08-28 fleet outage. Same two episodes reported, four false alarms
		// gone. Day-of failures are not lost either — they carry a non-zero
		// exit that scheduler_health reads from launchctl the same session.
		staleAfter: 84 * time.Hour,
		hint:       "tail -5 ~/workshop/outputs/memvault/logs/synthesis.log — 看最後一次 Step 5/5 停在哪",
	},
	{
		tool: "ws-codegraph-sync",
		// A heartbeat the runner writes on its *synced* path only, because
		// neither of the two cheaper readings works here.
		//
		// The exit code cannot carry the finding: ws_codegraph_sync.py returns
		// 0 for "skipped" — a lock held by a live pid, a missing .codegraph/ —
		// so scheduler_health reads a repo whose graph has stopped tracking it
		// as a clean run. That is the 2026-08-31 outage exactly: 1958 files
		// behind for three days, queries answering the whole time, just from an
		// older graph.
		//
		// codegraph.db's own mtime cannot carry it either, and this probe used
		// to key on that. A sync over an unchanged repo reports "no changes"
		// and writes nothing, so the mtime measures *whether the repo changed*
		// — the owner's work rhythm — and not whether the index is current.
		// Measured 2026-09-01 off the index's own `files` table (3,628 tracked
		// paths, the authoritative list of what codegraph watches here),
		// replaying the 2h cycle over 120 days: 172 stretches where no tracked
		// file changed, of which 46 ran past 12h, 22 past 24h, 7 past 48h, and
		// the longest 144h. So the old 12h bound was not "thin", it was a
		// false alarm roughly every 2.6 days, and it stood at 10.15h out of 12h
		// on the day this was written — due to fire that same afternoon with
		// every one of the five preceding syncs having succeeded.
		//
		// There is no threshold that fixes that. Silence needs ~168h, and the
		// outage this exists for lasted 72h; anything wide enough to be quiet
		// is wide enough to miss it. Only a different file breaks the tie.
		//
		// "Synced" includes "no changes" — that is the index confirmed current,
		// which is the effect. It excludes skipped and failed, so the stale
		// lock above still shows up here. See the runner: the write sits on the
		// success path of _sync(), and TestCodegraphHeartbeatIsWrittenByRunner
		// fails if someone removes it and leaves this probe unable to fire.
		relPath: "workshop/.codegraph/last-sync",
		// 12h against a measured worst benign silence of ~7.4h (the 5.4h
		// machine outage above, plus one 2h StartInterval). Unlike the old
		// reading, this advances every cycle whether or not the repo changed,
		// so the headroom is real rather than borrowed from a quiet weekend.
		staleAfter: 12 * time.Hour,
		hint:       "~/.local/bin/python3 ~/workshop/schedules/runners/ws_codegraph_sync.py（三態 synced/skipped/failed；只有 synced 會寫 heartbeat）",
	},
	{
		tool: "security-desk",
		// The plugin's per-turn Stop review is off for every session
		// (ENABLE_STOP_REVIEW=0) because sessions sharing a checkout each
		// reviewed and reported the same change. One interactive session
		// reviews uncommitted changes instead, idling on a background
		// `security_desk.py wait` that rescans every 10 minutes and exits when
		// that session is gone. So when the session is closed nothing reviews
		// them — silently.
		//
		// security_desk.py touches last_scan only when a scan finds nothing
		// left to review or `done` records a reviewed batch. Creating or
		// resuming a batch does not touch it, so a desk that keeps scanning
		// but never finishes a review goes stale here too.
		relPath: ".claude/security/desk/last_scan",
		// 12h, unmeasured at ship (2026-12-13). The expected benign silence is
		// an overnight sleep with the desk left open; the background wait
		// rescans within 10 minutes of waking. Recalibrate against a week of
		// real last_scan readings before tightening.
		staleAfter: 12 * time.Hour,
		hint:       "在 ~/workshop 開一個 session 輸入 /security-desk；狀態看 ~/.local/bin/python3 ~/.claude/scripts/security_desk.py status",
	},
	// ws-session-redactor-sweep belongs to this family and cannot be probed
	// here. Its state file is written by the SessionEnd hook on every session,
	// so its mtime measures whether anyone used this machine, not whether the
	// 02:50 sweep ran — green every single day the sweep was dead. The evidence
	// it needs is a query, not a timestamp:
	//   SELECT max(processed_at) FROM processed_sessions
	//    WHERE trigger LIKE 'scheduled%'
	// Adding a probe struct that cannot express that would be worse than the
	// gap, because a decorative probe is read as coverage.
}

func toolLivenessHandle(_, _ string, _ map[string]any, _ string) core.HookResult {
	home, err := os.UserHomeDir()
	if err != nil {
		return core.Allow()
	}
	return toolLivenessReport(livenessProbes, home, time.Now(), true)
}

func toolLivenessReport(probes []livenessProbe, home string, now time.Time, withDelta bool) core.HookResult {
	var stale []string
	for _, p := range probes {
		at, ok := toolLivenessLastEffect(home, p)
		if !ok {
			// Absent is "cannot tell", not "dead": the tool may never have been
			// installed on this machine. Reporting it would make the notice
			// permanent, and a permanent notice is furniture.
			continue
		}
		age := now.Sub(at)
		if age <= p.staleAfter {
			continue
		}
		// No space between the age and 沒有產出: toolLivenessAge already ends in
		// a CJK unit, and "91 天 沒有產出" reads as a typo in the banner.
		stale = append(stale, fmt.Sprintf("%s 已 %s沒有產出 — %s", p.tool, toolLivenessAge(age), p.hint))
	}

	if len(stale) == 0 {
		return core.Allow()
	}
	sort.Strings(stale)

	notice := core.Notice{
		Tag:    "tool-liveness",
		Level:  core.LevelAlert,
		Head:   fmt.Sprintf("%d 個工具裝著但沒在運作", len(stale)),
		Detail: strings.Join(stale, "\n"),
	}
	if withDelta {
		notice.Delta = core.NoticeDelta("tool-liveness", "", "", len(stale))
	}
	return notice.Result()
}

// toolLivenessLastEffect returns when the probe's evidence last advanced, and
// whether there is any evidence to read at all. The second return is the
// "cannot tell" arm: a missing file, an unreadable directory, or a directory
// holding nothing finished are all states where the tool may simply never have
// run here, which is not the same finding as a tool that stopped working.
func toolLivenessLastEffect(home string, p livenessProbe) (time.Time, bool) {
	path := filepath.Join(home, p.relPath)
	if p.newestSuffix == "" {
		info, err := os.Stat(path)
		if err != nil {
			return time.Time{}, false
		}
		return info.ModTime(), true
	}

	entries, err := os.ReadDir(path)
	if err != nil {
		return time.Time{}, false
	}
	var newest time.Time
	found := false
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), p.newestSuffix) {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		if !found || info.ModTime().After(newest) {
			newest, found = info.ModTime(), true
		}
	}
	return newest, found
}

func toolLivenessAge(d time.Duration) string {
	if days := int(d.Hours() / 24); days >= 1 {
		return fmt.Sprintf("%d 天", days)
	}
	return fmt.Sprintf("%d 小時", int(d.Hours()))
}
