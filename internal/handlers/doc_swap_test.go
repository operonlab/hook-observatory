package handlers

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// dswTestEnv points the handler at a throwaway tree and restores the package
// vars afterwards. Against the real paths these tests read the operator's live
// managed list and delete real receipts mid-session — the receipts are
// single-use, so a deleted one reads as "the gate was never run".
//
// TestMain is already taken by verify_commit_test.go, so this is per-test.
func dswTestEnv(t *testing.T) (root string) {
	t.Helper()
	root = t.TempDir()

	oldManaged, oldReceipts := dswManagedFile, dswReceiptDir
	t.Cleanup(func() {
		dswManagedFile, dswReceiptDir = oldManaged, oldReceipts
	})

	dswManagedFile = filepath.Join(root, "managed.txt")
	dswReceiptDir = filepath.Join(root, "receipts")
	if err := os.MkdirAll(dswReceiptDir, 0o755); err != nil {
		t.Fatalf("mkdir receipts: %v", err)
	}
	// One glob per shape the real list uses: an exact file and a directory
	// wildcard.
	docsDir := filepath.Join(root, "docs")
	if err := os.MkdirAll(docsDir, 0o755); err != nil {
		t.Fatalf("mkdir docs: %v", err)
	}
	list := "# comment line is skipped\n\n" +
		filepath.Join(docsDir, "*.md") + "\n" +
		filepath.Join(root, "CLAUDE.md") + "\n"
	if err := os.WriteFile(dswManagedFile, []byte(list), 0o644); err != nil {
		t.Fatalf("write managed.txt: %v", err)
	}
	return root
}

func dswWrite(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func dswSHA(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

func dswFileReceipt(t *testing.T, target, oldSHA, newSHA, verdict string) string {
	t.Helper()
	rec := dswReceipt{
		Old:     target,
		New:     target + ".new",
		OldSHA:  oldSHA,
		NewSHA:  newSHA,
		TS:      1757300000,
		Verdict: verdict,
	}
	raw, err := json.Marshal(rec)
	if err != nil {
		t.Fatalf("marshal receipt: %v", err)
	}
	path := dswReceiptPath(target)
	dswWrite(t, path, string(raw))
	return path
}

// bashInput is the tool_input shape the dispatcher hands a Bash PreToolUse
// handler. rawInput carries cwd, which is how relative paths resolve.
func dswBash(command, cwd string) (map[string]any, string) {
	raw, _ := json.Marshal(map[string]string{"cwd": cwd})
	return map[string]any{"command": command}, string(raw)
}

func TestDocSwapUnmanagedMvAllows(t *testing.T) {
	root := dswTestEnv(t)
	target := filepath.Join(root, "scratch.md")
	dswWrite(t, target, "old\n")
	dswWrite(t, target+".new", "new\n")

	in, rawIn := dswBash("mv "+target+".new "+target, root)
	res := docSwapBash("PreToolUse", "Bash", in, rawIn)
	if res.IsBlock() {
		t.Errorf("unmanaged path must not need a receipt, got block: %q", res.Reason)
	}
}

func TestDocSwapManagedMvWithoutReceiptBlocks(t *testing.T) {
	root := dswTestEnv(t)
	target := filepath.Join(root, "docs", "guide.md")
	dswWrite(t, target, "old\n")
	dswWrite(t, target+".new", "new\n")

	in, rawIn := dswBash("mv "+target+".new "+target, root)
	res := docSwapBash("PreToolUse", "Bash", in, rawIn)
	if !res.IsBlock() {
		t.Fatalf("managed swap with no receipt must block, got decision=%q", res.Decision)
	}
	if !strings.Contains(res.Reason, "doc-swap-gate.py") {
		t.Errorf("block reason must name the gate to run, got %q", res.Reason)
	}
}

// The receipt records which two files the gate compared. Editing the candidate
// afterwards is the case a bare "the gate ran once" marker cannot see.
func TestDocSwapManagedMvStaleShaBlocks(t *testing.T) {
	cases := []struct {
		name          string
		oldOnDisk     string
		newOnDisk     string
		receiptOldSHA string
		receiptNewSHA string
		wantIn        string
	}{
		{
			name:          "candidate edited after gate",
			oldOnDisk:     "old\n",
			newOnDisk:     "new v2\n",
			receiptOldSHA: dswSHA("old\n"),
			receiptNewSHA: dswSHA("new\n"),
			wantIn:        "候選檔",
		},
		{
			name:          "original touched after gate",
			oldOnDisk:     "old edited\n",
			newOnDisk:     "new\n",
			receiptOldSHA: dswSHA("old\n"),
			receiptNewSHA: dswSHA("new\n"),
			wantIn:        "原檔",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := dswTestEnv(t)
			target := filepath.Join(root, "docs", "guide.md")
			dswWrite(t, target, tc.oldOnDisk)
			dswWrite(t, target+".new", tc.newOnDisk)
			receipt := dswFileReceipt(t, target, tc.receiptOldSHA, tc.receiptNewSHA, "PASS")

			in, rawIn := dswBash("mv "+target+".new "+target, root)
			res := docSwapBash("PreToolUse", "Bash", in, rawIn)
			if !res.IsBlock() {
				t.Fatalf("sha mismatch must block, got decision=%q", res.Decision)
			}
			if !strings.Contains(res.Reason, tc.wantIn) {
				t.Errorf("reason must say which side is off (want %q), got %q", tc.wantIn, res.Reason)
			}
			// A block leaves the receipt in place: the operator reruns the gate,
			// which overwrites it. Consuming it here would turn one mismatch into
			// a second, more confusing block.
			if _, err := os.Stat(receipt); err != nil {
				t.Errorf("receipt must survive a block, stat: %v", err)
			}
		})
	}
}

func TestDocSwapManagedMvMatchingReceiptAllowsAndConsumes(t *testing.T) {
	root := dswTestEnv(t)
	target := filepath.Join(root, "docs", "guide.md")
	dswWrite(t, target, "old\n")
	dswWrite(t, target+".new", "new\n")
	receipt := dswFileReceipt(t, target, dswSHA("old\n"), dswSHA("new\n"), "PASS")

	in, rawIn := dswBash("mv "+target+".new "+target, root)
	res := docSwapBash("PreToolUse", "Bash", in, rawIn)
	if res.IsBlock() {
		t.Fatalf("matching receipt must allow, got block: %q", res.Reason)
	}
	if _, err := os.Stat(receipt); !os.IsNotExist(err) {
		t.Errorf("receipt must be consumed so the next mv cannot ride on it, stat err=%v", err)
	}

	// Second swap of the same file, same bytes: the comparison is gone, so this
	// one has to earn its own.
	res2 := docSwapBash("PreToolUse", "Bash", in, rawIn)
	if !res2.IsBlock() {
		t.Errorf("second swap on a consumed receipt must block, got decision=%q", res2.Decision)
	}
}

func TestDocSwapManagedMvNonPassVerdictBlocks(t *testing.T) {
	root := dswTestEnv(t)
	target := filepath.Join(root, "docs", "guide.md")
	dswWrite(t, target, "old\n")
	dswWrite(t, target+".new", "new\n")
	dswFileReceipt(t, target, dswSHA("old\n"), dswSHA("new\n"), "REVISE")

	in, rawIn := dswBash("mv "+target+".new "+target, root)
	res := docSwapBash("PreToolUse", "Bash", in, rawIn)
	if !res.IsBlock() {
		t.Fatalf("verdict REVISE must block, got decision=%q", res.Decision)
	}
}

// Relative paths are the ordinary form when the session is already in the
// directory. If cwd resolution is wrong, the target never matches a glob and
// the gate is silently absent — the failure direction is "allowed".
func TestDocSwapRelativePathResolvesAgainstCwd(t *testing.T) {
	root := dswTestEnv(t)
	target := filepath.Join(root, "docs", "guide.md")
	dswWrite(t, target, "old\n")
	dswWrite(t, target+".new", "new\n")

	in, rawIn := dswBash("mv guide.md.new guide.md", filepath.Join(root, "docs"))
	res := docSwapBash("PreToolUse", "Bash", in, rawIn)
	if !res.IsBlock() {
		t.Errorf("relative mv inside the managed dir must be gated, got decision=%q", res.Decision)
	}
}

// A `cd` earlier in the command moves the shell before the mv runs, so a
// relative target resolved against the hook's cwd says nothing about where the
// file really lands. Resolved-as-unmanaged + cd in the command → fail closed.
func TestDocSwapRelativeTargetAfterCdBlocks(t *testing.T) {
	root := dswTestEnv(t)
	docs := filepath.Join(root, "docs")
	dswWrite(t, filepath.Join(docs, "guide.md"), "old\n")
	dswWrite(t, filepath.Join(docs, "guide.md.new"), "new\n")

	in, rawIn := dswBash("cd "+docs+" && mv guide.md.new guide.md", root)
	res := docSwapBash("PreToolUse", "Bash", in, rawIn)
	if !res.IsBlock() {
		t.Fatalf("relative mv after cd must fail closed, got decision=%q", res.Decision)
	}
	if !strings.Contains(res.Reason, "絕對路徑") {
		t.Errorf("block reason must ask for an absolute path, got %q", res.Reason)
	}
}

// The swap literal quoted inside a commit message is text, not a command. The
// live handler blocked exactly this commit on 2026-09-08 while the shell cwd
// happened to be a managed directory.
func TestDocSwapMvInsideQuotedStringIsNotACommand(t *testing.T) {
	root := dswTestEnv(t)
	docs := filepath.Join(root, "docs")
	dswWrite(t, filepath.Join(docs, "guide.md"), "old\n")

	in, rawIn := dswBash(`git commit -m "doc_swap: cd ~/x && mv guide.md.new guide.md was allowed"`, docs)
	res := docSwapBash("PreToolUse", "Bash", in, rawIn)
	if res.IsBlock() {
		t.Errorf("mv inside a quoted string must not be treated as a swap, got block: %q", res.Reason)
	}
}

// Quoted paths are still the real thing: `mv "X.new" "X"` is the swap.
func TestDocSwapQuotedPathsStillSeen(t *testing.T) {
	root := dswTestEnv(t)
	target := filepath.Join(root, "docs", "guide.md")
	dswWrite(t, target, "old\n")
	dswWrite(t, target+".new", "new\n")

	in, rawIn := dswBash(`mv "`+target+`.new" '`+target+`'`, root)
	res := docSwapBash("PreToolUse", "Bash", in, rawIn)
	if !res.IsBlock() {
		t.Fatalf("quoted managed swap with no receipt must block, got decision=%q", res.Decision)
	}
}

func TestDocSwapWriteOverManagedFileBlocks(t *testing.T) {
	root := dswTestEnv(t)
	existing := filepath.Join(root, "docs", "guide.md")
	dswWrite(t, existing, "old\n")

	_, rawIn := dswBash("", root)

	res := docSwapWrite("PreToolUse", "Write", map[string]any{"file_path": existing}, rawIn)
	if !res.IsBlock() {
		t.Fatalf("whole-file Write over a managed doc must block, got decision=%q", res.Decision)
	}
	if !strings.Contains(res.Reason, ".new") {
		t.Errorf("block must name the candidate path, got %q", res.Reason)
	}

	// Writing the candidate is the protocol.
	res = docSwapWrite("PreToolUse", "Write", map[string]any{"file_path": existing + ".new"}, rawIn)
	if res.IsBlock() {
		t.Errorf("writing <X>.new must allow, got block: %q", res.Reason)
	}

	// A managed path that does not exist yet has nothing to compare against.
	fresh := filepath.Join(root, "docs", "brand-new.md")
	res = docSwapWrite("PreToolUse", "Write", map[string]any{"file_path": fresh}, rawIn)
	if res.IsBlock() {
		t.Errorf("creating a managed doc must allow, got block: %q", res.Reason)
	}

	// Unmanaged files are none of this handler's business.
	other := filepath.Join(root, "notes.txt")
	dswWrite(t, other, "x\n")
	res = docSwapWrite("PreToolUse", "Write", map[string]any{"file_path": other}, rawIn)
	if res.IsBlock() {
		t.Errorf("unmanaged Write must allow, got block: %q", res.Reason)
	}
}

func TestDocSwapEditPureInsertionWarns(t *testing.T) {
	root := dswTestEnv(t)
	target := filepath.Join(root, "docs", "guide.md")
	dswWrite(t, target, "old\n")
	_, rawIn := dswBash("", root)

	twenty := strings.Repeat("new line\n", 20)
	res := docSwapEdit("PostToolUse", "Edit", map[string]any{
		"file_path":  target,
		"old_string": "## Section",
		"new_string": "## Section\n" + twenty,
	}, rawIn)
	if res.Message == "" {
		t.Fatalf("20-line pure insertion into a managed doc must warn, got %+v", res)
	}
	if res.IsBlock() {
		t.Errorf("PostToolUse warning must not block (the write already happened): %q", res.Reason)
	}
	if !strings.Contains(res.Message, "rewrite-and-swap") {
		t.Errorf("message must point at the protocol, got %q", res.Message)
	}
}

func TestDocSwapEditQuietCases(t *testing.T) {
	root := dswTestEnv(t)
	managed := filepath.Join(root, "docs", "guide.md")
	unmanaged := filepath.Join(root, "notes.txt")
	_, rawIn := dswBash("", root)

	twenty := strings.Repeat("new line\n", 20)
	cases := []struct {
		name               string
		path               string
		oldStr, newStr     string
		whyItShouldBeQuiet string
	}{
		{
			name: "small append", path: managed,
			oldStr: "## Section", newStr: "## Section\n" + strings.Repeat("x\n", 5),
			whyItShouldBeQuiet: "ordinary maintenance, under the growth threshold",
		},
		{
			name: "large rewrite that also deletes", path: managed,
			oldStr: strings.Repeat("old\n", 10), newStr: twenty + twenty,
			whyItShouldBeQuiet: "not a pure insertion — something was replaced",
		},
		{
			name: "large insertion into an unmanaged file", path: unmanaged,
			oldStr: "anchor", newStr: "anchor\n" + twenty,
			whyItShouldBeQuiet: "the protocol only covers managed docs",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res := docSwapEdit("PostToolUse", "Edit", map[string]any{
				"file_path":  tc.path,
				"old_string": tc.oldStr,
				"new_string": tc.newStr,
			}, rawIn)
			if res.Message != "" {
				t.Errorf("expected silence (%s), got %q", tc.whyItShouldBeQuiet, res.Message)
			}
		})
	}
}

// A missing managed list must not turn every document edit into a block. The
// message is the part that matters: without it, a broken install is
// indistinguishable from "nothing is managed".
func TestDocSwapMissingManagedListFailsOpenLoudly(t *testing.T) {
	root := dswTestEnv(t)
	target := filepath.Join(root, "docs", "guide.md")
	dswWrite(t, target, "old\n")
	dswWrite(t, target+".new", "new\n")
	if err := os.Remove(dswManagedFile); err != nil {
		t.Fatalf("remove managed.txt: %v", err)
	}

	in, rawIn := dswBash("mv "+target+".new "+target, root)
	res := docSwapBash("PreToolUse", "Bash", in, rawIn)
	if res.IsBlock() {
		t.Errorf("unreadable managed.txt must fail open, got block: %q", res.Reason)
	}
	if !strings.Contains(res.Message, "managed.txt") {
		t.Errorf("fail-open must say the gate is not standing, got %q", res.Message)
	}

	res = docSwapWrite("PreToolUse", "Write", map[string]any{"file_path": target}, rawIn)
	if res.IsBlock() {
		t.Errorf("Write must fail open too, got block: %q", res.Reason)
	}
}

// Commands that are not a swap, and tools that are not this handler's, must be
// cheap no-ops — the Bash surface sees every command in the session.
func TestDocSwapIrrelevantInputAllows(t *testing.T) {
	root := dswTestEnv(t)
	_, rawIn := dswBash("", root)

	if res := docSwapBash("PreToolUse", "Bash", map[string]any{"command": "ls -la"}, rawIn); res.IsBlock() || res.Message != "" {
		t.Errorf("non-mv command must be a silent no-op, got %+v", res)
	}
	if res := docSwapBash("PreToolUse", "Write", map[string]any{"command": "mv a.new a"}, rawIn); res.IsBlock() {
		t.Errorf("non-Bash tool on the Bash handler must allow, got %q", res.Reason)
	}
	if res := docSwapWrite("PreToolUse", "Bash", map[string]any{"file_path": "x"}, rawIn); res.IsBlock() {
		t.Errorf("non-Write tool on the Write handler must allow, got %q", res.Reason)
	}
	if res := docSwapEdit("PostToolUse", "Write", map[string]any{"file_path": "x"}, rawIn); res.Message != "" {
		t.Errorf("non-Edit tool on the Edit handler must be silent, got %q", res.Message)
	}
}

// dswUndoTestEnv adds a throwaway undo directory on top of dswTestEnv.
func dswUndoTestEnv(t *testing.T) (root, undo string) {
	t.Helper()
	root = dswTestEnv(t)
	old := dswUndoDir
	t.Cleanup(func() { dswUndoDir = old })
	dswUndoDir = filepath.Join(root, "undo")
	return root, filepath.Join(root, "undo")
}

func dswUndoFiles(t *testing.T, undo string) []string {
	t.Helper()
	ents, err := os.ReadDir(undo)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatalf("read undo dir: %v", err)
	}
	var out []string
	for _, e := range ents {
		out = append(out, e.Name())
	}
	return out
}

// A large in-place deletion from a managed doc is the one change the Write gate
// cannot see: Edit goes straight to disk and the cards are only committed once a
// day. The file as it was must be on disk before the Edit runs.
func TestDocSwapEditDeletionKeepsACopyFirst(t *testing.T) {
	root, undo := dswUndoTestEnv(t)
	target := filepath.Join(root, "docs", "card.md")
	section := "## Old section\n" + strings.Repeat("一段之後會被刪掉的內容。", 30) + "\n"
	original := "# Card\n\n" + section + "## Kept\nstays\n"
	dswWrite(t, target, original)
	_, rawIn := dswBash("", root)

	res := docSwapEditDeletion("PreToolUse", "Edit", map[string]any{
		"file_path": target, "old_string": section, "new_string": "",
	}, rawIn)
	if res.IsBlock() {
		t.Fatalf("a deletion is kept, not blocked: %q", res.Reason)
	}
	if !strings.Contains(res.Message, "留底") {
		t.Errorf("the message must say a copy was kept, got %q", res.Message)
	}
	files := dswUndoFiles(t, undo)
	if len(files) != 1 {
		t.Fatalf("want one copy, got %v", files)
	}
	got, err := os.ReadFile(filepath.Join(undo, files[0]))
	if err != nil || string(got) != original {
		t.Fatalf("the copy must be the file as it was before the Edit (err=%v)", err)
	}
}

func TestDocSwapEditDeletionKeepsOnlyTheLastThree(t *testing.T) {
	root, undo := dswUndoTestEnv(t)
	target := filepath.Join(root, "docs", "card.md")
	other := filepath.Join(root, "docs", "other.md")
	big := strings.Repeat("要刪掉的字", 60)
	dswWrite(t, other, "# Other\n"+big)
	_, rawIn := dswBash("", root)
	docSwapEditDeletion("PreToolUse", "Edit", map[string]any{"file_path": other, "old_string": big, "new_string": ""}, rawIn)
	for i := 0; i < 5; i++ {
		dswWrite(t, target, fmt.Sprintf("# Card v%d\n%s", i, big))
		docSwapEditDeletion("PreToolUse", "Edit", map[string]any{"file_path": target, "old_string": big, "new_string": ""}, rawIn)
	}
	var mine, theirs int
	var newest string
	for _, f := range dswUndoFiles(t, undo) {
		if strings.HasPrefix(f, "card.md.") {
			mine++
			if f > newest {
				newest = f
			}
		} else if strings.HasPrefix(f, "other.md.") {
			theirs++
		}
	}
	if mine != 3 || theirs != 1 {
		t.Fatalf("want the last 3 copies of card.md and other.md's own copy untouched, got card=%d other=%d", mine, theirs)
	}
	got, _ := os.ReadFile(filepath.Join(undo, newest))
	if !strings.HasPrefix(string(got), "# Card v4") {
		t.Errorf("the newest copy must be the last version, got %q", string(got)[:12])
	}
}

func TestDocSwapEditDeletionQuietCases(t *testing.T) {
	root, undo := dswUndoTestEnv(t)
	managed := filepath.Join(root, "docs", "card.md")
	unmanaged := filepath.Join(root, "notes.txt")
	small := "少少幾個字"
	big := strings.Repeat("要刪掉的字", 60)
	dswWrite(t, managed, "# Card\n"+big+small)
	dswWrite(t, unmanaged, big)
	_, rawIn := dswBash("", root)
	cases := []struct{ name, path, oldStr, newStr string }{
		{"small deletion", managed, small, ""},
		{"same-size replacement", managed, big, strings.Repeat("換成的字詞", 60)},
		{"growth", managed, small, small + big},
		{"unmanaged file", unmanaged, big, ""},
	}
	for _, c := range cases {
		res := docSwapEditDeletion("PreToolUse", "Edit", map[string]any{"file_path": c.path, "old_string": c.oldStr, "new_string": c.newStr}, rawIn)
		if res.Message != "" || res.IsBlock() {
			t.Errorf("%s: want silence, got %+v", c.name, res)
		}
	}
	if files := dswUndoFiles(t, undo); len(files) != 0 {
		t.Errorf("no copy should be kept for these, got %v", files)
	}
}

// replace_all removes every occurrence, so a 150-character cut repeated ten
// times is 1500 characters gone even though old_string alone is under the bar.
func TestDocSwapEditDeletionCountsReplaceAll(t *testing.T) {
	root, undo := dswUndoTestEnv(t)
	target := filepath.Join(root, "docs", "card.md")
	chunk := strings.Repeat("樣", 150)
	dswWrite(t, target, "# Card\n"+strings.Repeat(chunk+"\n", 10))
	_, rawIn := dswBash("", root)
	docSwapEditDeletion("PreToolUse", "Edit", map[string]any{
		"file_path": target, "old_string": chunk, "new_string": "", "replace_all": true,
	}, rawIn)
	if files := dswUndoFiles(t, undo); len(files) != 1 {
		t.Fatalf("10 x 150 characters removed must keep a copy, got %v", files)
	}
}

func TestDocSwapEditDeletionThresholdEdge(t *testing.T) {
	root, undo := dswUndoTestEnv(t)
	target := filepath.Join(root, "docs", "card.md")
	_, rawIn := dswBash("", root)
	for _, n := range []int{dswDeletionRunes - 1, dswDeletionRunes} {
		cut := strings.Repeat("字", n)
		dswWrite(t, target, "# Card\n"+cut)
		docSwapEditDeletion("PreToolUse", "Edit", map[string]any{"file_path": target, "old_string": cut, "new_string": ""}, rawIn)
	}
	if files := dswUndoFiles(t, undo); len(files) != 1 {
		t.Fatalf("only the %d-character cut keeps a copy, got %v", dswDeletionRunes, files)
	}
}

// A copy named earlier than older ones (the clock moved back) must not be the one
// pruned: the message would point at a file that is gone.
func TestDocSwapEditDeletionSurvivesClockGoingBack(t *testing.T) {
	root, undo := dswUndoTestEnv(t)
	target := filepath.Join(root, "docs", "card.md")
	big := strings.Repeat("要刪掉的字", 60)
	dswWrite(t, target, "# Card\n"+big)
	sum := sha256.Sum256([]byte(target))
	prefix := "card.md." + hex.EncodeToString(sum[:8]) + "."
	if err := os.MkdirAll(undo, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, ts := range []string{"29990101T000000.000000001", "29990101T000000.000000002", "29990101T000000.000000003"} {
		dswWrite(t, filepath.Join(undo, prefix+ts), "future")
	}
	dswWrite(t, filepath.Join(undo, prefix+"20000101T000000.000000000.tmp"), "half-written")
	_, rawIn := dswBash("", root)
	res := docSwapEditDeletion("PreToolUse", "Edit", map[string]any{"file_path": target, "old_string": big, "new_string": ""}, rawIn)
	var kept string
	n := 0
	for _, f := range dswUndoFiles(t, undo) {
		if strings.HasSuffix(f, ".tmp") {
			continue
		}
		n++
		if b, _ := os.ReadFile(filepath.Join(undo, f)); strings.HasPrefix(string(b), "# Card") {
			kept = f
		}
	}
	if kept == "" {
		t.Fatalf("the copy just made was pruned; message was %q", res.Message)
	}
	if n != dswUndoKeep {
		t.Errorf("want %d copies kept, got %d", dswUndoKeep, n)
	}
	if !strings.Contains(res.Message, kept) {
		t.Errorf("message must name the copy that exists (%s), got %q", kept, res.Message)
	}
}

func TestDocSwapEditDeletionMissingTargetIsQuiet(t *testing.T) {
	root, undo := dswUndoTestEnv(t)
	_, rawIn := dswBash("", root)
	res := docSwapEditDeletion("PreToolUse", "Edit", map[string]any{
		"file_path": filepath.Join(root, "docs", "gone.md"), "old_string": strings.Repeat("字", 300), "new_string": "",
	}, rawIn)
	if res.Message != "" || res.IsBlock() {
		t.Errorf("the Edit itself will fail on a missing file; this handler should stay quiet, got %+v", res)
	}
	if files := dswUndoFiles(t, undo); len(files) != 0 {
		t.Errorf("nothing to copy, got %v", files)
	}
}
