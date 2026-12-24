package handlers

import (
	"path/filepath"
	"testing"
)

// Each of these does write a commit, by a road that does not look like one.
func TestIndirectCommitsStayGated(t *testing.T) {
	for _, command := range []string{
		"printf -v 'a[$(git commit -qm x)]' %s 1",
		`python3 -c 'import os; os.__dict__["system"]("git commit -qm x")'`,
		`python3 -c 'import os; vars(os)["system"]("git commit -qm x")'`,
		"echo 'git commit -qm x' > s.sh; git -c diff.external='sh s.sh' diff HEAD",
		"echo 'git commit -qm x' > s.sh; GIT_EXTERNAL_DIFF='sh s.sh' git diff HEAD",
		"echo 'git commit -qm x' > s.sh; export GIT_EXTERNAL_DIFF='sh s.sh'; git diff HEAD",
		"echo 'git commit -qm x' > s.sh; git fetch --upload-pack='sh s.sh' .",
		"echo 'git commit -qm x' > s.sh; git push --receive-pack='sh s.sh' .",
		"echo 'git commit -qm x' > s.sh; EDITOR='sh s.sh' git tag -a v1",
		"echo 'git commit -qm x' > s.sh; printf '[diff]\\n external = sh s.sh\\n' >> .git/config; git diff HEAD",
		`python3 -c 'import os; f = os.system; f("git commit -qm x")'`,
		`python3 -c 'from os.path import os as o; g = getattr; g(o, "sys" + "tem")("git commit -qm x")'`,
		`python3 -c 'e = eval; e("git commit -qm x")'`,
		`codex login exec "git commit -qm x"`,
	} {
		if _, gated := vcGatedCommand(command); !gated {
			t.Errorf("not gated: %s", command)
		}
	}
	for _, command := range []string{
		`rg "git commit" docs`, `printf '%s\n' "never git commit here"`,
		`python3 -c 'print("git commit"); print(__name__)'`,
		`python3 -c 'import re; print(re.compile("git commit").pattern)'`,
		`codex exec --sandbox read-only "Do not git commit."`, `git fetch origin && echo "git commit later"`, `git log --grep "git commit"`,
	} {
		if _, gated := vcGatedCommand(command); gated {
			t.Errorf("gated: %s", command)
		}
	}
}

func TestDocSwapIsQuietWhereItWasNeverSetUp(t *testing.T) {
	old := dswManagedFile
	defer func() { dswManagedFile = old }()
	dir := t.TempDir()
	dswManagedFile = filepath.Join(dir, "never", "managed.txt")
	if globs, err := dswManagedGlobs(); err != nil || len(globs) != 0 {
		t.Errorf("no directory: globs=%v err=%v", globs, err)
	}
	dswManagedFile = filepath.Join(dir, "managed.txt")
	if _, err := dswManagedGlobs(); err == nil {
		t.Error("a directory without its list must be reported")
	}
}

func TestCommonBrowserToolsCountAsALook(t *testing.T) {
	for _, name := range []string{"mcp__chrome-devtools__take_screenshot", "mcp__puppeteer__puppeteer_screenshot", "mcp__playwright__browser_navigate"} {
		if !uiToolRe.MatchString(name) {
			t.Errorf("%s", name)
		}
	}
	for _, command := range []string{"agent-browser open http://localhost:3000", "npx cypress run"} {
		if !uiLookRe.MatchString(command) {
			t.Errorf("%s", command)
		}
	}
	if uiToolRe.MatchString("Edit") || uiToolRe.MatchString("Bash") {
		t.Error("an ordinary tool counted as a look")
	}
}
