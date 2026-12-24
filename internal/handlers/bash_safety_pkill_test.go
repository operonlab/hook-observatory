package handlers

import "testing"

func TestPkillOptionAfterPattern(t *testing.T) {
	defer func(v bool) { pkillReadsLateOptionsAsPatterns = v }(pkillReadsLateOptionsAsPatterns)
	pkillReadsLateOptionsAsPatterns = true
	for cmd, blocked := range map[string]bool{
		`pkill -f 'my-app/bridge.py$' -u $USER -n 2>/dev/null; lsof -ti tcp:1`: true,
		`cd /x && pkill -f bridge.py -n`:                                       true,
		`echo hi | /usr/bin/pkill bridge -9`:                                   true,
		`FOO=1 pkill "a b" -u someone`:                                         true,
		`x=$(pkill -f bridge -n)`:                                              true,
		`pkill -n -u $USER -f 'bridge.py$'`:                                    false,
		`pkill -TERM -f bridge.py 2>/dev/null`:                                 false,
		`pkill -9 -fu someone bridge.py`:                                       false,
		`pkill -f -- '-u weird'`:                                               false,
		`pkill -f "server --port 1 -u me"`:                                     false,
		`pgrep -f bridge.py -u $USER`:                                          false,
		`echo "never write pkill -f x -u me"`:                                  false,
		`pkill -f bridge.py # -9 later`:                                        false,
		`pkill -f bridge.py >> log -a`:                                         true,
		`pkill -f bridge.py >> -log`:                                           false,
		`pkill -f bridge.py && ls -la`:                                         false,
	} {
		if got := checkCommand(cmd); (got != "") != blocked {
			t.Errorf("%s: blocked=%v, reason %q", cmd, got != "", got)
		}
	}
}
