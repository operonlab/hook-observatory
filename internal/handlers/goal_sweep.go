// Package handlers — goal_sweep.go
// SessionStart handler.
// Stands down goals left armed by sessions idle past goalkeep's cutoff. A
// passing gate leaves a goal "active" for good, so resuming an old session
// would otherwise run a gate whose scratchpad is long gone. `goalkeep start`
// sweeps too, but only when some session arms; this catches the resume itself.
//
// The rule (cutoff, what counts as idle, how the file is rewritten) lives in
// stations/goalkeep/cli.py `sweep`. This only runs it, so the two writers of
// the goalkeep dir cannot drift apart on it.
package handlers

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/joneshong/hook-observatory/internal/core"
)

const goalSweepTimeout = 5 * time.Second

func init() {
	core.Register("SessionStart", core.Entry{
		Matcher:    "",
		Handler:    goalSweepHandle,
		Critical:   false,
		ModuleName: "stopgate",
	})
}

// goalSweepCmd is a var so tests can point it at a stub CLI.
var goalSweepCmd = func() []string {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil
	}
	return []string{
		filepath.Join(home, ".local", "bin", "python3"),
		filepath.Join(home, "workshop", "stations", "goalkeep", "cli.py"),
		"sweep", "--json",
	}
}

type goalSweepResult struct {
	Swept []struct {
		SessionID string `json:"session_id"`
		IdleDays  int    `json:"idle_days"`
	} `json:"swept"`
}

func goalSweepHandle(eventType, _ string, _ map[string]any, rawInput string) core.HookResult {
	if eventType != "SessionStart" {
		return core.Allow()
	}
	argv := goalSweepCmd()
	// No goalkeep here (another machine, a test HOME): nothing could have
	// armed a goal, so there is nothing to sweep and nothing to report.
	if len(argv) < 2 {
		return core.Allow()
	}
	for _, p := range argv[:2] {
		if _, err := os.Stat(p); err != nil {
			return core.Allow()
		}
	}

	res := core.RunCmdWithEnv(argv, "", goalSweepTimeout, "",
		append(os.Environ(), "GOALKEEP_DIR="+goalKeepDir))
	var out goalSweepResult
	switch {
	case res == nil:
		return goalSweepFailed("啟動不了")
	case res.TimedOut:
		return goalSweepFailed(fmt.Sprintf("超過 %s", goalSweepTimeout))
	case res.ExitCode != 0:
		return goalSweepFailed(fmt.Sprintf("exit %d", res.ExitCode))
	case json.Unmarshal([]byte(res.Stdout), &out) != nil:
		return goalSweepFailed("輸出不是 JSON")
	}

	// Other sessions' goals are housekeeping, not news; only the session that
	// just started needs to know its own gate is gone.
	var input map[string]any
	_ = json.Unmarshal([]byte(rawInput), &input)
	self := strField(input, "session_id")
	for _, s := range out.Swept {
		if self != "" && s.SessionID == self {
			return core.Notice{
				Tag:    "goal-sweep",
				Level:  core.LevelInfo,
				Head:   "這個 session 的 goal 已撤下",
				Detail: fmt.Sprintf("閒置 %d 天，gate 不再擋收工", s.IdleDays),
				Action: "要續作就重新 goal arm",
			}.Result()
		}
	}
	return core.Allow()
}

func goalSweepFailed(why string) core.HookResult {
	return core.Notice{
		Tag:    "goal-sweep",
		Level:  core.LevelAlert,
		Head:   "goal 過期清理沒跑成",
		Detail: why,
		Action: "~/.local/bin/python3 ~/workshop/stations/goalkeep/cli.py sweep",
	}.Result()
}
