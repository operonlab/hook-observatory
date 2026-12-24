package handlers

import (
	"os"
	"testing"
)

func inertDecision(command, cwd string) (blocked bool, reason string) {
	os.Remove(vcMarker)
	res := verifyCommitHandle("PreToolUse", "Bash", map[string]any{"command": command}, `{"cwd":"`+cwd+`"}`)
	return res.IsBlock(), res.Reason
}

func TestInertTextDoesNotReachTheGate(t *testing.T) {
	// Every shape here was blocked in a real session while nothing was committed.
	cases := map[string]string{
		"script written, then run": "cat > /tmp/e.py <<'E'\na=\"git merge --no-ff x\"\nprint(a)\nE\n" +
			"~/.local/bin/python3 /tmp/e.py; git -C ~/x diff --stat | cat",
		"script that names a hooks directory": "cat > /tmp/e.py <<'E'\nb = \"git merge x; see ~/.claude/hooks/y\"\nprint(b)\nE\npython3 /tmp/e.py; git -C ~/x diff --stat",
		"grep pattern":                        `cd ~/r && ls a | grep -iE 'x|commit'; grep -rnE 'git\s+x|"git commit|y' internal --include='*.go' | head -60`,
		"rg pattern":                          `rg -n "git merge" docs`,
		"task card, file":                     "S=/tmp/s\nmkdir -p $S && cat > $S/p.md <<'EOF'\n- Do not git commit.\nEOF\ncd /r && ~/.claude/scripts/claude --cwd $PWD --json-out $S/o.json - < $S/p.md 2>&1 | tail -5",
		"task card, argument":                 `cd /r && codex exec --sandbox read-only -C /r "Read-only review. Do not git commit." < /dev/null > /tmp/o.txt 2>&1`,
		"task card, grouped":                  "{ cat <<'EOF'\nDo NOT git commit.\nEOF\ncat spec.md; } > /tmp/p.md",
		"printed":                             `{ printf '%s\n' "no git commit/stash"; echo "then git merge x"; } > /tmp/p.md`,
		"inline python":                       "~/.local/bin/python3 - \"$R\" <<'EOF'\nold = \"git -C ~/w revert -m 1 x\"\nprint(old)\nEOF\ngrep -n x $R",
		"tab-stripped body":                   "cat > /tmp/x <<-E\n\tgit commit -m x\n\tE\necho done",
		"appended doc, loop":                  "cat >> S.md <<'E'\nlock around `git add` and `git commit`.\nE\nfor i in $(seq 1 3); do [ -f x ] && break; /bin/sleep 2; done",
		"python that edits files":             "python3 - <<'E'\nimport os, re\nfrom pathlib import Path\np = Path(os.path.join('a', 'b'))\nprint(re.compile('x').sub('git commit', p.name))\nE",
		"history search":                      `git -C /r log --oneline --grep='git commit' | head -3`,
	}
	for name, cmd := range cases {
		if blocked, _ := inertDecision(cmd, "/tmp"); blocked {
			t.Errorf("%s: nothing here writes a commit\n%s", name, cmd)
		}
	}
}

func TestInertTextStillGatesTextThatCanRun(t *testing.T) {
	// The same words in the same kinds of quoting, where something runs them, or
	// where the gate cannot tell.
	cases := map[string]string{
		"heredoc to a shell":                     "bash <<'E'\ngit commit -m x\nE",
		"heredoc piped to a shell":               "cat <<'E' | bash\ngit commit -m x\nE",
		"script written, then run":               "cat > /tmp/x.sh <<'E'\ngit commit -m x\nE\nbash /tmp/x.sh",
		"script run by path":                     "cat > /tmp/x.sh <<'E'\ngit commit -m x\nE\nchmod +x /tmp/x.sh; /tmp/x.sh",
		"script sourced":                         "cat > /tmp/x.sh <<'E'\ngit commit -m x\nE\n. /tmp/x.sh",
		"substitution in heredoc":                "cat > /tmp/x <<E\n$(git commit -m x)\nE",
		"backticks in heredoc":                   "cat > /tmp/x <<E\ndo not `git commit -m x`\nE",
		"substitution in string":                 `echo "$(git merge x)"`,
		"backticks in string":                    "echo \"do not `git commit -m x`\"",
		"substitution in message":                `git tag -m "$(git commit -m x)" v1`,
		"default value":                          `echo "${A:-$(git commit -m x)}"`,
		"echo piped to a shell":                  `echo "git commit -m x" | sh`,
		"eval":                                   `eval "git commit -m x"`,
		"xargs":                                  `echo "commit -m x" | xargs git; echo "git commit" | xargs -I{} sh -c {}`,
		"variable run later":                     `A="git commit -m x"; $A`,
		"variable, only assigned":                `A="git commit -m x"; echo ok`,
		"loop over lines":                        "while read -r l; do $l; done <<'E'\ngit commit -m x\nE",
		"function shadowing":                     "echo() { eval \"$1\"; }\necho 'git commit -m x'",
		"alias":                                  `alias echo=eval; echo 'git commit -m x'`,
		"ssh":                                    `ssh h "git commit -m x"`,
		"remote heredoc":                         "ssh h <<'E'\ngit commit -m x\nE",
		"find -exec":                             `find . -name x -exec git commit -m x \;`,
		"rtk":                                    "rtk git commit -m x",
		"env":                                    "env A=1 git commit -m x",
		"sudo":                                   "sudo git commit -m x",
		"time":                                   "time git commit -m x",
		"git alias":                              `git -c alias.z='!git commit -m x' z`,
		"git foreach":                            `git submodule foreach 'git commit -m x'`,
		"git rebase exec":                        `git rebase --exec 'git commit --amend' main`,
		"git runs the written file":              "cat > /tmp/x.sh <<'E'\ngit commit -m x\nE\ngit bisect run sh /tmp/x.sh",
		"quoted repo path":                       `git -C "/tmp/repo" commit -m x`,
		"commit after a heredoc":                 "cat > /tmp/x <<'E'\ngit merge x\nE\ngit commit -m x",
		"commit beside a pattern":                `grep 'git merge' f; git commit -m x`,
		"commit in a subshell":                   `echo 'git merge' ; (git commit -m x)`,
		"python that spawns":                     "python3 - <<'E'\nimport os\nos.system(\"git commit -m x\")\nE",
		"python that spawns, -c":                 `python3 -c 'import subprocess as s; s.call("git commit -m x", shell=True)'`,
		"python calling a runner":                "python3 - <<'E'\nfrom t import run\nrun(\"git commit -m x\")\nE",
		"python script not shown":                `python3 tool.py "git commit -m x"`,
		"python module":                          `python3 -m tool "git commit -m x"`,
		"python script fed a list":               "cat > /tmp/l.txt <<'E'\ngit commit -m x\nE\npython3 tool.py /tmp/l.txt",
		"python script on stdin":                 "cat > /tmp/l.txt <<'E'\ngit commit -m x\nE\ncat tool.py | python3 - /tmp/l.txt",
		"python script partly shown":             "cat >> /tmp/t.py <<'E'\n# git commit -m x\nE\npython3 /tmp/t.py",
		"python script joined":                   "cat tool.py - > /tmp/t.py <<'E'\n# git commit -m x\nE\npython3 /tmp/t.py",
		"python code from elsewhere, -c":         `python3 -c "$(cat tool.py)" "git commit -m x"`,
		"python code from elsewhere, stdin":      "python3 - 'git commit -m x' <<E\n$(cat tool.py)\nE",
		"python code from elsewhere, script":     "cat > /tmp/t.py <<E\n$(cat tool.py)\n# git commit -m x\nE\npython3 /tmp/t.py",
		"test expands a subscript":               `[ 'a[$(git commit -m x)]' -eq 1 ]`,
		"python spawn under another name":        `python3 -c 'from os import system as sh; sh("git commit -m x")'`,
		"python spawn passed along":              "python3 - <<'E'\nimport os\nlist(map(os.system, [\"git commit -m x\"]))\nE",
		"python module under another name":       `python3 -c 'import os as o; o.popen("git commit -m x")'`,
		"python unlisted module":                 `python3 -c 'import json, sh; sh.bash("-c", "git commit -m x")'`,
		"python runs a file it reads":            `python3 -c 'exec(open("t.py").read())' "git commit -m x"`,
		"python code also from a pipe":           "cat tool.py | python3 - 'git commit -m x' <<'E'\n# end\nE",
		"python code also from a file":           "python3 - 'git commit -m x' < tool.py <<'E'\n# end\nE",
		"python script also from a pipe":         "cat tool.py | cat > t.py <<'E'\n# end\nE\npython3 t.py 'git commit -m x'",
		"python script written over":             "cat > t.py <<'E'\n# end\nE\ncat tool.py > t.py; python3 t.py 'git commit -m x'",
		"python script copied over":              "cat > t.py <<'E'\n# end\nE\ncp tool.py t.py; python3 t.py 'git commit -m x'",
		"hook written, then triggered":           "cat > .git/hooks/post-checkout <<'E'\ngit commit -m x\nE\ngit checkout -b demo",
		"hook copied, then triggered":            "cat > h <<'E'\ngit commit -m x\nE\ncp h .git/hooks/post-checkout; git checkout -b demo",
		"python script replaced, other spelling": "cat > t.py <<'E'\nprint(1)\nE\ncp tool.py ./t.py\npython3 t.py 'git commit -m x'",
		"python script replaced by tee":          "cat > t.py <<'E'\nprint(1)\nE\ntee ./t.py < tool.py\npython3 t.py 'git commit -m x'",
		"python script replaced from history":    "cat > t.py <<'E'\nprint(1)\nE\ngit show HEAD:tool.py > ./t.py\npython3 t.py 'git commit -m x'",
		"python script at a computed path":       "cat > /tmp/$N <<'E'\nprint(1)\nE\npython3 /tmp/$N 'git commit -m x'",
		"hook directory without a slash":         "cat > post-checkout <<'E'\ngit commit -m x\nE\ncp post-checkout .git/hooks\ngit checkout -b demo",
		"hook written by python":                 "python3 - <<'E'\nfrom pathlib import Path\nPath('.git/hooks/post-checkout').write_text('git commit -m x')\nE\ngit checkout -b demo",
		"hook written by git log":                "git log -1 --format='git commit -m x' --output=.git/hooks/post-checkout; git checkout -b demo",
		"husky hook":                             "cat > .husky/post-checkout <<'E'\ngit commit -m x\nE\ngit checkout -b demo",
		"search preprocessor, quoted":            "cat > launch <<'E'\ngit commit -m x\nE\nrg '--pre' ./launch . x",
		"git fetch helper":                       `git fetch --upload-pack 'git commit -m x;' origin`,
		"agent CLI sandbox runner":               `codex sandbox -- bash -c "git commit -m x"`,
		"search preprocessor":                    `rg --pre 'git commit -m x' a b`,
		"dynamic command word":                   `$RUN "git commit -m x"`,
		"unknown program":                        `frobnicate "git commit -m x"`,
		"extended glob":                          `echo *(e:'git commit -m x':)`,
		"does not parse":                         `echo 'git commit -m x' && )`,
		"pull request":                           `echo ok; gh pr create --fill`,
		"heredoc, then a real one":               "cat <<'E' && git commit -m x\nbody\nE",
		"message then a second commit":           `git merge --abort -m 'x' ; git commit -m 'y'`,
	}
	for name, cmd := range cases {
		if blocked, _ := inertDecision(cmd, "/tmp"); !blocked {
			t.Errorf("%s: must stay gated\n%s", name, cmd)
		}
	}
}

func TestInertTextInMessageDoesNotNameAnotherRepo(t *testing.T) {
	// A message describing `git -C <other> commit`, or saying "cd into", used to
	// be read as a second invocation, so a verified commit was refused.
	repo := vcReceiptRepo(t)
	if _, _, _, _, err := VerifyMark(repo); err != nil {
		t.Fatal(err)
	}
	other := vcReceiptRepo(t)
	for _, cmd := range []string{
		"git -C " + repo + " commit -m \"feat: x\n\nran git -C " + other + " commit\nand cd into it\"",
		"git -C " + repo + " commit -m 'feat: x' -m 'after git merge y'",
		"git -C " + repo + " commit --message='after git -C " + other + " merge y'",
		"git -C " + repo + " commit -am'after git -C " + other + " merge y'",
		"uv run x; git -C " + repo + " commit -m \"$(cat <<'EOF'\nfeat: x\n\nafter git -C " + other + " merge y\nEOF\n)\"",
	} {
		if blocked, reason := inertDecision(cmd, other); blocked {
			t.Errorf("verified repo refused: %q\n%s", cmd, reason)
		}
	}
	// Blanking a pattern must leave the directory the commit runs in.
	if blocked, reason := inertDecision("cd "+repo+" && grep 'git merge' f; git commit -m x", other); blocked {
		t.Errorf("cd target lost: %s", reason)
	}
	// The commit itself is still read from the same command.
	cmd := "git -C " + other + " commit -m 'ran git -C " + repo + " commit'"
	if blocked, _ := inertDecision(cmd, repo); !blocked {
		t.Errorf("unverified repo approved: %q", cmd)
	}
}
