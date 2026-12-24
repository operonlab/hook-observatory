package handlers

import (
	"path/filepath"
	"regexp"
	"strings"

	"mvdan.cc/sh/v3/syntax"
)

// The commit gates match text, so a task card saying "do not git commit", a
// grep for those words, or a message mentioning them was held like a commit.
//
// This only ever subtracts. The regex still decides; text is blanked first when
// nothing in the command could run it, and anything unrecognised — an unlisted
// program, a command word held in a variable, a syntax error — leaves the
// command exactly as it was. Looking for git calls in the parse tree instead
// would have to list every wrapper (eval, xargs, ssh, sudo, …) and would let
// through each one it forgot.
//
// ponytail: one unlisted program keeps the whole command on the plain regex.
// Tracking which program receives which text would free a few more; do that if
// those blocks turn out to be common.

// vcPassive programs never run text they are given, as arguments or on stdin.
// sed, awk, find and env are absent on purpose: each has a way to run a command.
// The agent CLIs take a prompt; an agent told to commit does so in its own
// process, the same as when its task card was written beforehand.
var vcPassive = vcSet(`: basename break cat claude cmp
	continue cp cut date diff dirname echo egrep exit false fgrep grep head jq ls
	mkdir mv printf pwd rg rm seq sleep sort stat tail tee touch tr true
	uniq wc`)

// vcPassiveGit subcommands run no command taken from their arguments or from a
// file. Their arguments are never blanked, only commit messages are.
var vcPassiveGit = vcSet(`add branch checkout cherry-pick commit diff fetch init
	log ls-files merge merge-base push remote reset restore rev-list rev-parse
	revert show stash status switch tag worktree`)

// Python source is read by what it may import, not by what it must not call: a
// spawn function imported under another name matches no list of calls.
var (
	vcPyModules = vcSet(`argparse ast base64 collections csv datetime difflib
		functools glob hashlib io itertools json math os os.path pathlib random re
		shutil statistics string sys textwrap time typing unicodedata`)
	vcPyImport = regexp.MustCompile(`(?:\bfrom\s+(\S+)\s+)?\bimport\b([^\n;#'"]*)`)
	vcPyRuns   = regexp.MustCompile(`__(dict|builtins|class|globals|getattribute|import|loader|spec|subclasses)__|\b(system|popen|posix_spawn\w*|spawn[lv]\w*|exec[lv]\w*|fork|forkpty|startfile|getattr|attrgetter|methodcaller|vars|globals|locals)\b|\.\s*(exec|spawn)|(^|[^.\w])(eval|exec|compile)\b`)
)

// vcMessageFlag is git's -m, alone or at the end of a cluster such as -am.
var vcMessageFlag = regexp.MustCompile(`^-[aAiqnosv]*m$`)

// vcGitHooks: git runs these files by itself, and there are too many ways to
// write one (a redirect, cp, Python, log --output) to follow each. Naming them
// next to a git command that could set one off is enough to hold back.
var (
	vcGitHooks = regexp.MustCompile(`\bhooks\b|hooksPath|\.husky`)
	vcGitReads = vcSet(`diff log ls-files merge-base rev-list rev-parse show status`)
)

// vcGitPrograms: settings that make a reading git command start a program (an
// external diff, a pager, an editor, a transport), or a file that holds them.
var vcGitPrograms = regexp.MustCompile(`\bGIT_[A-Z_]+=|\b(EDITOR|VISUAL|PAGER|PATH|SSH_\w+|LD_\w+|DYLD_\w+)=|\bgit/config\b|\.git\b[^\s;|&]*/config\b|\.gitconfig\b|\.gitattributes\b|\bgit\b[^\n;|&]*\s(-c|--config-env|--exec-path|--exec|--ext-diff|--textconv|--up\w*|--rec\w*|-O\S+|--open-files-in-pager)\b`)

// vcRunsCommand matches the search options that start another program.
var vcRunsCommand = regexp.MustCompile(`^['"]*--(pre|filter|pager|hostname-bin)\b`)

func vcSet(names string) map[string]bool {
	set := map[string]bool{}
	for _, name := range strings.Fields(names) {
		set[name] = true
	}
	return set
}

// vcGatedCommand returns the command as the gates should read it, and whether
// it can write a commit or open a pull request.
func vcGatedCommand(command string) (string, bool) {
	if !reCommitGate.MatchString(command) {
		return command, false
	}
	command = vcBlankInertText(command)
	return command, reCommitGate.MatchString(command) && !vcOnlyNoCommitForms(command)
}

// vcBlankInertText overwrites text that cannot run. Offsets are preserved.
func vcBlankInertText(command string) string {
	file, err := syntax.NewParser().Parse(strings.NewReader(command), "")
	if err != nil {
		return command
	}
	source := func(n syntax.Node) string { return command[n.Pos().Offset():n.End().Offset()] }

	var messages, texts []*syntax.Word
	passive, hooks := !vcGitPrograms.MatchString(command), vcGitHooks.MatchString(command)
	scripts := map[string]bool{} // files whose whole content is a heredoc here
	var fed []syntax.Node        // commands reading from a pipe
	matches := func(words []*syntax.Word, re *regexp.Regexp) bool {
		for _, word := range words {
			if re.MatchString(source(word)) {
				return true
			}
		}
		return false
	}
	syntax.Walk(file, func(node syntax.Node) bool {
		if pipe, ok := node.(*syntax.BinaryCmd); ok && (pipe.Op == syntax.Pipe || pipe.Op == syntax.PipeAll) {
			fed = append(fed, pipe.Y)
		}
		stmt, ok := node.(*syntax.Stmt)
		if !ok {
			return true
		}
		// shown: a heredoc is all this command reads. zsh joins every input it
		// is given, so a pipe or a second redirect adds text not seen here.
		shown, inputs := false, 0
		for _, r := range stmt.Redirs {
			switch r.Op {
			case syntax.Hdoc, syntax.DashHdoc:
				inputs++
				if r.Hdoc != nil {
					texts = append(texts, r.Hdoc)
					shown = vcLiteral(r.Hdoc.Parts)
				}
			case syntax.RdrIn, syntax.RdrInOut, syntax.DplIn, syntax.WordHdoc:
				inputs++
			}
		}
		shown = shown && inputs == 1
		for _, n := range fed {
			shown = shown && (stmt.Pos().Offset() < n.Pos().Offset() || stmt.Pos().Offset() >= n.End().Offset())
		}
		call, ok := stmt.Cmd.(*syntax.CallExpr)
		if !ok || len(call.Args) == 0 {
			return true
		}
		name, args := filepath.Base(call.Args[0].Lit()), call.Args[1:]
		if name == "cat" && shown && len(args) == 0 {
			for _, r := range stmt.Redirs {
				// Named twice: written here, run later. A third mention may be
				// another command replacing it, however the path is spelled.
				path := source(r.Word)
				base := filepath.Base(path)
				if r.Op == syntax.RdrOut && !strings.Contains(base, "$") && strings.Count(command, base) == 2 {
					scripts[path] = true
				}
			}
		}
		switch {
		case name == "git":
			sub, rest := vcGitSubcommand(args)
			passive = passive && vcPassiveGit[sub] && (!hooks || vcGitReads[sub])
			if sub == "commit" || sub == "merge" || sub == "tag" {
				messages = append(messages, vcMessageWords(rest)...)
			}
			if sub == "log" || sub == "show" { // nothing they are given is run
				texts = append(texts, rest...)
			}
			return true
		case name == "cd" || name == "[" || name == "test":
			// The gates read the directory. A test on array subscripts can
			// expand its operands.
			return true
		case name == "printf" && len(args) > 0 && strings.HasPrefix(source(args[0]), "-v"):
			passive = false // zsh runs a substitution held in the subscript it assigns to
		case name == "python3" || name == "python":
			passive = passive && vcPythonShown(args, shown, scripts, source) && vcPythonPlain(command)
		case name == "codex":
			passive = passive && len(args) > 0 && args[0].Lit() == "exec"
		case vcPassive[name]:
			passive = passive && !matches(args, vcRunsCommand)
		default:
			passive = false
		}
		texts = append(texts, args...)
		return true
	})

	out := []byte(command)
	for _, word := range messages {
		vcBlankWord(out, word)
	}
	if passive {
		for _, word := range texts {
			vcBlankWord(out, word)
		}
	}
	return string(out)
}

// vcBlankWord overwrites the literal parts of a word. Substitutions and
// expansions stay: those do run.
func vcBlankWord(out []byte, word *syntax.Word) {
	blank := func(n syntax.Node) {
		for i := n.Pos().Offset(); i < n.End().Offset(); i++ {
			out[i] = '_'
		}
	}
	var parts func([]syntax.WordPart)
	parts = func(list []syntax.WordPart) {
		for _, part := range list {
			switch part := part.(type) {
			case *syntax.Lit, *syntax.SglQuoted:
				blank(part)
			case *syntax.DblQuoted:
				parts(part.Parts)
			case *syntax.CmdSubst:
				// -m "$(cat <<'EOF' … EOF)" is how most messages arrive.
				if hdoc := vcCatHeredoc(part); hdoc != nil {
					parts(hdoc.Parts)
				}
			}
		}
	}
	parts(word.Parts)
}

// vcGitSubcommand skips the global options reCommitGate knows about.
func vcGitSubcommand(args []*syntax.Word) (string, []*syntax.Word) {
	for len(args) >= 2 && (args[0].Lit() == "-C" || args[0].Lit() == "-c") {
		args = args[2:]
	}
	if len(args) == 0 {
		return "", nil
	}
	return args[0].Lit(), args[1:]
}

// vcMessageWords picks the words that carry a -m/--message value, in the forms
// git accepts. A glued form blanks the flag along with its value.
func vcMessageWords(args []*syntax.Word) (words []*syntax.Word) {
	for i := 0; i < len(args); i++ {
		first, ok := args[i].Parts[0].(*syntax.Lit)
		if !ok {
			continue
		}
		switch flag := first.Value; {
		case flag == "--":
			return words
		case strings.HasPrefix(flag, "--message="):
			words = append(words, args[i])
		case flag == "--message" || vcMessageFlag.MatchString(flag):
			if len(args[i].Parts) > 1 { // -m'text'
				words = append(words, args[i])
			} else if i++; i < len(args) {
				words = append(words, args[i])
			}
		}
	}
	return words
}

// vcPythonShown reports whether the Python about to run is in the command
// itself: -c, a heredoc on stdin, or a script the command has just written.
func vcPythonShown(args []*syntax.Word, heredoc bool, scripts map[string]bool, source func(syntax.Node) string) bool {
	for i, arg := range args {
		flag := arg.Lit()
		switch {
		case flag == "-c":
			return i+1 < len(args) && vcLiteral(args[i+1].Parts)
		case flag == "-":
			return heredoc
		case flag == "-m":
			return false
		case !strings.HasPrefix(flag, "-"):
			return scripts[source(arg)]
		}
	}
	return heredoc
}

// vcLiteral reports whether the shell passes these parts on unchanged.
func vcLiteral(parts []syntax.WordPart) bool {
	for _, part := range parts {
		switch part := part.(type) {
		case *syntax.Lit, *syntax.SglQuoted:
		case *syntax.DblQuoted:
			if !vcLiteral(part.Parts) {
				return false
			}
		default:
			return false
		}
	}
	return true
}

// vcPythonPlain reports whether every import in the text is a listed module
// under its own name and nothing there starts a program.
func vcPythonPlain(text string) bool {
	if vcPyRuns.MatchString(text) {
		return false
	}
	for _, m := range vcPyImport.FindAllStringSubmatch(text, -1) {
		from, names := m[1], strings.Split(m[2], ",")
		if from != "" {
			if from == "os" || !vcPyModules[from] {
				return false
			}
			continue
		}
		for _, name := range names {
			if !vcPyModules[strings.TrimSpace(name)] {
				return false
			}
		}
	}
	return true
}

// vcCatHeredoc returns the body of $(cat <<EOF … EOF), or nil for any other
// substitution.
func vcCatHeredoc(sub *syntax.CmdSubst) *syntax.Word {
	if len(sub.Stmts) != 1 {
		return nil
	}
	stmt := sub.Stmts[0]
	call, ok := stmt.Cmd.(*syntax.CallExpr)
	if ok && len(call.Args) == 1 && call.Args[0].Lit() == "cat" && len(stmt.Redirs) == 1 {
		return stmt.Redirs[0].Hdoc
	}
	return nil
}
