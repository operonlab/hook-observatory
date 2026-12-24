package handlers

// doc_swap.go — the chokepoint for rewrite-and-swap on managed documents.
//
// The protocol it enforces: write the replacement to `<X>.new`, run
// `~/.claude/scripts/doc-swap-gate.py <X>` (which compares the two and files a
// receipt), then `mv <X>.new <X>`. Without something standing in front of that
// mv, running the gate is a thing one remembers to do, and per
// measurement-discipline §9 a check with no path that must pass through it has
// not landed — it is an SDK, not a gate.
//
// Three surfaces, because there are three ways to change a managed document:
//
//	PreToolUse  Bash   the mv itself — blocked without a matching receipt
//	PreToolUse  Write  a whole-file overwrite — blocked, it skips the protocol
//	PostToolUse Edit   a large pure insertion — warned, not blocked
//	PreToolUse  Edit   a large deletion — the file as it was is copied aside first
//
// The Edit surface warns rather than blocks for two reasons. PostToolUse fires
// after the write, so a block cannot prevent anything — it can only argue. And
// the shape it detects (a big append with nothing deleted) is a smell, not a
// violation: the protocol exists so that growth forces a look at what became
// stale, and an append that deletes nothing never had that look.
//
// FAIL-OPEN ON A MISSING LIST
// ---------------------------
// If managed.txt cannot be read, every surface allows and says so once. A gate
// that blocks on a measurement it could not take teaches people to route around
// it, and the failure mode here (an unmanaged file gets swapped) is recoverable
// in a way that "cannot edit any document" during a broken install is not.

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/joneshong/hook-observatory/internal/core"
)

func init() {
	core.Register("PreToolUse", core.Entry{
		Matcher:    "Bash",
		Handler:    docSwapBash,
		Critical:   true,
		ModuleName: "doc_swap",
	})
	core.Register("PreToolUse", core.Entry{
		Matcher:    "Write",
		Handler:    docSwapWrite,
		Critical:   true,
		ModuleName: "doc_swap",
	})
	core.Register("PreToolUse", core.Entry{
		Matcher: "Edit",
		Handler: docSwapEditDeletion,
		// Critical though it never blocks: a deferrable handler is skipped when
		// the turn runs out of budget, and then the Edit goes ahead with no copy
		// and no word about it. It does work only on a large deletion.
		Critical:   true,
		ModuleName: "doc_swap",
	})
	core.Register("PostToolUse", core.Entry{
		Matcher: "Edit",
		Handler: docSwapEdit,
		// Not critical: it warns about a write that already happened, so
		// dropping it when the turn is out of budget costs a hint, not a guard.
		Critical:   false,
		ModuleName: "doc_swap",
	})
}

// vars, not consts, so the tests can point the whole gate at a throwaway tree.
// Running the real paths from a test reads the operator's live managed list and
// deletes real receipts mid-session — the same reason vcMarker is a var.
// The env overrides exist for the same purpose outside Go tests.
var (
	dswManagedFile = dswPathFromEnv("DOC_SWAP_MANAGED", ".claude/data/doc-swap/managed.txt")
	dswReceiptDir  = dswPathFromEnv("DOC_SWAP_RECEIPTS", ".claude/data/doc-swap/receipts")
	dswUndoDir     = dswPathFromEnv("DOC_SWAP_UNDO", ".claude/data/doc-swap/undo")
)

// A deletion this large from a managed document gets a copy of the file kept
// first: the Write surface stops whole-file rewrites, but an Edit goes straight to
// disk. It keeps rather than blocks, because an agent stopped at the moment of
// writing answers by cutting what it wrote.
const (
	dswDeletionRunes = 200
	dswUndoKeep      = 3
)

func dswPathFromEnv(envKey, homeRel string) string {
	if v := strings.TrimSpace(os.Getenv(envKey)); v != "" {
		return expandHome(v)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, homeRel)
}

// dswWord is one shell word of the Bash command, plus whether it sits at
// command position (first word of the line, or first after ; & | ( ) newline).
type dswWord struct {
	text   string
	cmdPos bool
}

// dswShellWords splits the command the way a shell sees its words: quotes group
// and are removed, backslash escapes, and ; & | ( ) newline end a word and open
// a new command. Text inside quotes never sits at command position — which is
// the whole reason this exists: a plain regex over the command text fired on
// `mv x.md.new x.md` quoted inside a `git commit -m` message (2026-09-08, the
// commit of the cd fix below) and blocked the commit.
//
// ponytail: no $(...), backticks, heredocs, or `sudo mv`; a swap wrapped in any
// of those is invisible here. Widen only when a managed doc actually needs one —
// every widening is a new way to misparse a shell line.
func dswShellWords(command string) []dswWord {
	var (
		words    []dswWord
		cur      strings.Builder
		have     bool
		cmdPos   = true
		inSingle bool
		inDouble bool
	)
	flush := func() {
		if have {
			words = append(words, dswWord{text: cur.String(), cmdPos: cmdPos})
			cmdPos = false
		}
		cur.Reset()
		have = false
	}
	rs := []rune(command)
	for i := 0; i < len(rs); i++ {
		r := rs[i]
		switch {
		case inSingle:
			if r == '\'' {
				inSingle = false
			} else {
				cur.WriteRune(r)
			}
		case inDouble:
			switch {
			case r == '"':
				inDouble = false
			case r == '\\' && i+1 < len(rs):
				i++
				cur.WriteRune(rs[i])
			default:
				cur.WriteRune(r)
			}
		case r == '\'':
			inSingle, have = true, true
		case r == '"':
			inDouble, have = true, true
		case r == '\\' && i+1 < len(rs):
			i++
			cur.WriteRune(rs[i])
			have = true
		case r == ';' || r == '&' || r == '|' || r == '\n' || r == '(' || r == ')':
			flush()
			cmdPos = true
		case r == ' ' || r == '\t':
			flush()
		default:
			cur.WriteRune(r)
			have = true
		}
	}
	flush()
	return words
}

// dswFindSwap returns the source/target of the first `mv <X>.new <X>` found at
// command position, and whether a `cd` ran at command position before it.
func dswFindSwap(words []dswWord) (source, target string, afterCd, ok bool) {
	sawCd := false
	for i, w := range words {
		if !w.cmdPos {
			continue
		}
		if w.text == "cd" {
			sawCd = true
			continue
		}
		if w.text != "mv" {
			continue
		}
		var args []string
		for _, a := range words[i+1:] {
			if a.cmdPos {
				break
			}
			if strings.HasPrefix(a.text, "-") {
				continue
			}
			args = append(args, a.text)
		}
		if len(args) >= 2 && strings.HasSuffix(args[0], ".new") {
			return args[0], args[1], sawCd, true
		}
	}
	return "", "", false, false
}

// dswReceipt is what doc-swap-gate.py files when it passes. old_sha/new_sha pin
// the exact two files it compared: a receipt outlives the comparison it records,
// so without them "the gate passed at some point" would stand in for "the gate
// passed on these bytes".
type dswReceipt struct {
	Old     string `json:"old"`
	New     string `json:"new"`
	OldSHA  string `json:"old_sha"`
	NewSHA  string `json:"new_sha"`
	TS      int64  `json:"ts"`
	Verdict string `json:"verdict"`
}

const dswGateHint = "先跑 ~/.local/bin/python3 ~/.claude/scripts/doc-swap-gate.py <X>"

func docSwapBash(_, toolName string, toolInput map[string]any, rawInput string) core.HookResult {
	if toolName != "Bash" {
		return core.Allow()
	}
	command, _ := toolInput["command"].(string)
	rawSource, rawTarget, afterCd, ok := dswFindSwap(dswShellWords(command))
	if !ok {
		return core.Allow()
	}

	cwd := dswCwd(rawInput)
	source := dswAbs(rawSource, cwd)
	target := dswAbs(rawTarget, cwd)

	globs, listErr := dswManagedGlobs()
	if listErr != nil {
		return dswListUnreadable(listErr)
	}
	if !dswIsManaged(target, globs) {
		// A relative target was resolved against the hook's cwd, but a `cd`
		// earlier in the same command moves the shell somewhere else before
		// the mv runs. The first live probe (2026-09-08) walked through this:
		// `cd ~/.claude/references && mv x.md.new x.md` resolved to ~/x.md,
		// missed the managed list, and was allowed. Wrong direction, so
		// fail closed rather than guess where the shell ended up.
		if !filepath.IsAbs(rawTarget) && afterCd {
			return core.Block(fmt.Sprintf(
				"`mv %s %s` 用相對路徑且同一指令含 cd——hook 判不出 target 在哪、是否受管。用絕對路徑重下。",
				rawSource, rawTarget))
		}
		return core.Allow()
	}

	// The source must be the target's own candidate. `mv other.new X` puts bytes
	// into a managed file that no receipt describes, and the receipt below is
	// keyed on the target, so it would be checked against a file this command is
	// not moving.
	if source != target+".new" {
		return core.Block(fmt.Sprintf(
			"受管檔 swap 的來源必須是它自己的候選檔：預期 %s，實際 %s\n%s",
			target+".new", source, dswGateHint))
	}

	receiptPath := dswReceiptPath(target)
	raw, err := os.ReadFile(receiptPath)
	if err != nil {
		return core.Block("受管檔 swap 需要 gate receipt：" + dswGateHint)
	}
	var rec dswReceipt
	if json.Unmarshal(raw, &rec) != nil {
		return core.Block("受管檔 swap 的 receipt 解析不了（" + receiptPath + "）：" + dswGateHint)
	}
	if rec.Verdict != "PASS" {
		return core.Block(fmt.Sprintf(
			"受管檔 swap 被擋：receipt verdict=%q，不是 PASS。\n%s", rec.Verdict, dswGateHint))
	}
	if rec.Old != "" && rec.Old != target {
		return core.Block(fmt.Sprintf(
			"receipt 記的是 %s，不是 %s——這份 receipt 不對應這次 swap。\n%s",
			rec.Old, target, dswGateHint))
	}

	oldSHA, err := dswFileSHA(target)
	if err != nil {
		return core.Block(fmt.Sprintf("讀不到原檔 %s（%v），無法比對 receipt。\n%s", target, err, dswGateHint))
	}
	if oldSHA != rec.OldSHA {
		return core.Block(fmt.Sprintf(
			"原檔 %s 在 gate 跑過之後被動過（sha 不符），這份 receipt 不再對應現在的內容。\n%s",
			target, dswGateHint))
	}
	newSHA, err := dswFileSHA(source)
	if err != nil {
		return core.Block(fmt.Sprintf("讀不到候選檔 %s（%v），無法比對 receipt。\n%s", source, err, dswGateHint))
	}
	if newSHA != rec.NewSHA {
		return core.Block(fmt.Sprintf(
			"候選檔 %s 在 gate 跑過之後被改過（sha 不符），重跑 gate 再 swap。\n%s",
			source, dswGateHint))
	}

	// One receipt, one swap. Leaving it behind would let the next mv of the same
	// file ride on a comparison that already happened — which is the "verified
	// once, committed forever" hole verify_commit closed by consuming its marker.
	_ = os.Remove(receiptPath)
	return core.Allow()
}

func docSwapWrite(_, toolName string, toolInput map[string]any, rawInput string) core.HookResult {
	if toolName != "Write" {
		return core.Allow()
	}
	filePath, _ := toolInput["file_path"].(string)
	if filePath == "" {
		return core.Allow()
	}
	path := dswAbs(filePath, dswCwd(rawInput))
	// Writing the candidate is the protocol, not a violation of it.
	if strings.HasSuffix(path, ".new") {
		return core.Allow()
	}

	globs, listErr := dswManagedGlobs()
	if listErr != nil {
		return dswListUnreadable(listErr)
	}
	if !dswIsManaged(path, globs) {
		return core.Allow()
	}
	// A file that does not exist yet has nothing to compare against, so the gate
	// has nothing to say — creating a managed document is allowed outright.
	if _, err := os.Stat(path); err != nil {
		return core.Allow()
	}
	return core.Block(fmt.Sprintf(
		"受管檔不直接覆蓋：寫到 %s.new，跑 doc-swap-gate.py，再 mv", path))
}

// dswEditGrowthLines is where "an edit" becomes "a rewrite wearing an edit's
// clothes". Below it, an append is ordinary maintenance; above it, enough new
// material arrived that something it sits next to is likely stale.
const dswEditGrowthLines = 15

// dswPureInsertOldLines caps how much the edit may have replaced and still count
// as pure insertion. Two lines rather than zero because an append is usually
// anchored on the line (or heading) it follows.
const dswPureInsertOldLines = 2

func docSwapEdit(_, toolName string, toolInput map[string]any, rawInput string) core.HookResult {
	if toolName != "Edit" {
		return core.Allow()
	}
	filePath, _ := toolInput["file_path"].(string)
	if filePath == "" {
		return core.Allow()
	}
	oldStr, _ := toolInput["old_string"].(string)
	newStr, _ := toolInput["new_string"].(string)

	oldLines := dswLineCount(oldStr)
	newLines := dswLineCount(newStr)
	growth := newLines - oldLines
	if growth <= dswEditGrowthLines || oldLines > dswPureInsertOldLines {
		return core.Allow()
	}

	globs, listErr := dswManagedGlobs()
	if listErr != nil {
		return dswListUnreadable(listErr)
	}
	path := dswAbs(filePath, dswCwd(rawInput))
	if !dswIsManaged(path, globs) {
		return core.Allow()
	}
	return core.Message(fmt.Sprintf(
		"Edit 對受管檔純增 %d 行沒刪任何東西——哪一段過時了？大改請走 rewrite-and-swap（%s）",
		growth, filepath.Base(path)))
}

// docSwapEditDeletion copies a managed file aside before an Edit that removes
// dswDeletionRunes or more characters, keeping the last dswUndoKeep copies per
// file. A copy that cannot be made is reported, and the Edit still goes ahead.
func docSwapEditDeletion(_, toolName string, toolInput map[string]any, rawInput string) core.HookResult {
	if toolName != "Edit" {
		return core.Allow()
	}
	filePath, _ := toolInput["file_path"].(string)
	if filePath == "" {
		return core.Allow()
	}
	oldStr, _ := toolInput["old_string"].(string)
	newStr, _ := toolInput["new_string"].(string)
	replaceAll, _ := toolInput["replace_all"].(bool)
	perHit := utf8.RuneCountInString(oldStr) - utf8.RuneCountInString(newStr)
	if perHit <= 0 || (!replaceAll && perHit < dswDeletionRunes) {
		return core.Allow()
	}
	globs, listErr := dswManagedGlobs()
	if listErr != nil {
		return dswListUnreadable(listErr)
	}
	path := dswAbs(filePath, dswCwd(rawInput))
	if !dswIsManaged(path, globs) {
		return core.Allow()
	}
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return core.Allow() // the Edit fails on its own; a message here is noise
	}
	if err != nil {
		return core.Message(fmt.Sprintf("doc_swap: 讀不到 %s 來留底（%v），這次刪掉的內容沒有副本", filepath.Base(path), err))
	}
	removed := perHit
	if replaceAll && oldStr != "" {
		// replace_all removes every occurrence, not one
		removed = perHit * strings.Count(string(data), oldStr)
	}
	if removed < dswDeletionRunes {
		return core.Allow()
	}
	kept, err := dswKeepCopy(path, data)
	if err != nil {
		return core.Message(fmt.Sprintf("doc_swap: Edit 要從 %s 刪掉 %d 字，留底失敗（%v），這次刪掉的內容沒有副本", filepath.Base(path), removed, err))
	}
	return core.Message(fmt.Sprintf("Edit 要從 %s 刪掉 %d 字：刪除前的完整原檔已留底在 %s（每個檔留最近 %d 份）", filepath.Base(path), removed, kept, dswUndoKeep))
}

// dswKeepCopy writes data to the undo dir and prunes that file's older copies.
// Names are <base>.<path hash>.<UTC time>, so one file's copies sort by time and
// two files that share a base name never prune each other. The copy is written
// to <name>.tmp and renamed, so a half-written file (disk full) is never counted
// as a copy, and the copy just made is never the one pruned, even when the clock
// has gone back and its name sorts first.
func dswKeepCopy(path string, data []byte) (string, error) {
	if err := os.MkdirAll(dswUndoDir, 0o700); err != nil {
		return "", err
	}
	sum := sha256.Sum256([]byte(path))
	prefix := filepath.Base(path) + "." + hex.EncodeToString(sum[:8]) + "."
	dst := filepath.Join(dswUndoDir, prefix+time.Now().UTC().Format("20060102T150405.000000000"))
	tmp := dst + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		_ = os.Remove(tmp)
		return "", err
	}
	if err := os.Rename(tmp, dst); err != nil {
		_ = os.Remove(tmp)
		return "", err
	}
	ents, err := os.ReadDir(dswUndoDir)
	if err != nil {
		return dst, nil
	}
	var older []string
	for _, e := range ents {
		name := e.Name()
		if strings.HasPrefix(name, prefix) && !strings.HasSuffix(name, ".tmp") && name != filepath.Base(dst) {
			older = append(older, name)
		}
	}
	sort.Strings(older)
	for len(older) > dswUndoKeep-1 {
		_ = os.Remove(filepath.Join(dswUndoDir, older[0]))
		older = older[1:]
	}
	return dst, nil
}

// dswListUnreadable is the fail-open path: allow, and say once why the gate is
// not standing. Silence here would be indistinguishable from "nothing is
// managed", which is exactly the state a broken install produces.
func dswListUnreadable(err error) core.HookResult {
	return core.Message(fmt.Sprintf(
		"doc_swap: managed.txt 讀不到（%s：%v），受管文件的 swap 閘這次沒有生效",
		dswManagedFile, err))
}

// dswManagedGlobs reads the managed list. Blank lines and `#` comments are
// skipped; `~` is expanded so the patterns can be written the way they are read.
func dswManagedGlobs() ([]string, error) {
	if dswManagedFile == "" {
		return nil, fmt.Errorf("路徑未設定")
	}
	raw, err := os.ReadFile(dswManagedFile)
	if os.IsNotExist(err) {
		// No directory either: never set up, so nothing is managed. A directory
		// without the list is a broken install and is reported.
		if _, dirErr := os.Stat(filepath.Dir(dswManagedFile)); os.IsNotExist(dirErr) {
			return nil, nil
		}
	}
	if err != nil {
		return nil, err
	}
	var out []string
	for _, line := range strings.Split(string(raw), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		out = append(out, expandHome(line))
	}
	return out, nil
}

// dswIsManaged matches against filepath.Match, whose `*` stops at a separator —
// so `~/.claude/rules/*.md` covers the rules directory and not the tree beneath
// it, which is what the list reads as.
func dswIsManaged(path string, globs []string) bool {
	for _, g := range globs {
		if ok, err := filepath.Match(g, path); err == nil && ok {
			return true
		}
	}
	return false
}

// dswReceiptPath keys a receipt on the absolute path of the file being replaced.
// 16 hex is the gate script's convention; both sides must agree on the prefix
// length or every lookup misses and the gate blocks everything.
func dswReceiptPath(target string) string {
	sum := sha256.Sum256([]byte(target))
	return filepath.Join(dswReceiptDir, hex.EncodeToString(sum[:])[:16]+".json")
}

func dswFileSHA(path string) (string, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:]), nil
}

// dswCwd resolves relative paths in the command. The hook payload's cwd is the
// directory the tool call actually runs in; the dispatcher's own working
// directory is only a fallback, and the two differ whenever the session has
// moved.
func dswCwd(rawInput string) string {
	var payload struct {
		Cwd string `json:"cwd"`
	}
	if json.Unmarshal([]byte(rawInput), &payload) == nil && payload.Cwd != "" {
		return payload.Cwd
	}
	if wd, err := os.Getwd(); err == nil {
		return wd
	}
	return ""
}

func dswAbs(path, cwd string) string {
	path = expandHome(strings.TrimSpace(path))
	if !filepath.IsAbs(path) && cwd != "" {
		path = filepath.Join(cwd, path)
	}
	return filepath.Clean(path)
}

// dswLineCount counts lines the way a diff does: an empty string is zero lines,
// and a trailing newline does not invent one.
func dswLineCount(s string) int {
	if s == "" {
		return 0
	}
	return strings.Count(strings.TrimSuffix(s, "\n"), "\n") + 1
}
