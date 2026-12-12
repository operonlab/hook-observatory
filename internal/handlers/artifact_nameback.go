package handlers

import (
	"bytes"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/joneshong/hook-observatory/internal/core"
)

func init() {
	core.Register("PreToolUse", core.Entry{
		Matcher: "Artifact",
		Handler: artifactNamebackHandle,
		// Publishing is one-way: the page is on claude.ai before any deferred
		// handler would have run, so this one may not be dropped by the budget.
		Critical:   true,
		ModuleName: "rewrite",
	})
}

// artifactNamebackHandle lists the local directory names that appear in what is
// about to be pushed to claude.ai, and does nothing else.
//
// It deliberately makes NO sensitivity judgment — no allowlist, no "internal
// vs public" split, no severity. Egress is a standing blind spot, but a
// classifier here would be worse than nothing: it would hand back a clean bill
// of health for the names it failed to recognize, and that false reassurance is
// exactly what stops anyone from looking. So the handler reports what is there
// and leaves the decision upstream.
//
// The report goes to the model as well as to the operator (MessageToModel).
// Warn-only means the publish is not stopped, so a UI-only warning would land
// after the page is live; the model is the only reader that can still rewrite
// the page in the same turn.
//
// Warn-only and fail-open throughout: an unreadable path, a device node, or a
// missing inventory all return Allow() in silence. A file that was found but
// deliberately not read (over the size cap, binary) is NOT silent — it reports
// "not scanned", because silence there is indistinguishable from "scanned and
// clean". Kill switch: WORKSHOP_DISABLE_ARTIFACT_NAMEBACK=1.
func artifactNamebackHandle(_, toolName string, toolInput map[string]any, _ string) core.HookResult {
	if toolName != "Artifact" {
		return core.Allow()
	}
	if os.Getenv("WORKSHOP_DISABLE_ARTIFACT_NAMEBACK") == "1" {
		return core.Allow()
	}

	action := strings.ToLower(strings.TrimSpace(anGetString(toolInput, "action")))
	target, publishing := anbTargetFor(action)
	if !publishing {
		return core.Allow()
	}

	var corpus strings.Builder
	var notes []string

	if filePath := strings.TrimSpace(anGetString(toolInput, "file_path")); filePath != "" {
		f := anbReadCapped(expandHome(filePath))
		switch {
		case !f.found:
			// Nothing was read and nothing is claimed — stay silent.
		case f.oversize:
			notes = append(notes, "⚠️ "+target.noun+" "+anbHumanBytes(f.size)+
				" 超過掃描上限 "+anbHumanBytes(anbMaxFileBytes)+"，檔案內容未掃描（不等於乾淨）。")
		case f.binary && target.isAsset:
			// A binary asset holds no readable names; not scanning it is the
			// expected outcome rather than a gap worth reporting.
		case f.binary:
			notes = append(notes, "⚠️ "+target.noun+"含二進位內容，檔案內容未掃描（不等於乾淨）。")
		default:
			corpus.WriteString(f.content)
		}
	}

	// title / description / label ride along in the same tool input and are
	// published just as visibly as the page body — the tab name, the gallery
	// card, the version picker. Scanning only file_path covered one of four
	// egress entrances.
	for _, key := range anbPublishedTextKeys {
		if v := anGetString(toolInput, key); v != "" {
			corpus.WriteString("\n")
			corpus.WriteString(v)
		}
	}

	content := corpus.String()
	paths := anbLocalPaths(content)
	names := anbInventoryHits(content, len(paths) > 0)
	if len(paths) == 0 && len(names) == 0 && len(notes) == 0 {
		return core.Allow()
	}

	return core.MessageToModel(anbMessage(target, paths, names, notes))
}

// anbPublishedTextKeys are the non-file tool-input fields that end up visible on
// the published artifact.
var anbPublishedTextKeys = []string{"title", "description", "label"}

// anbMaxFileBytes caps the read so a 16MB artifact cannot stall the hook. Going
// over the cap is reported, not swallowed: an artifact that embeds its assets as
// data: URIs is routinely larger than this, and those are the pages most likely
// to carry a local path.
const anbMaxFileBytes = 8 << 20

// anbMaxReported truncates each list. The point is to prompt a look, not to
// produce an exhaustive inventory.
const anbMaxReported = 20

// anbMinBareName is a mechanical noise floor for matching an inventory name as
// a standalone word — not a judgment about which names matter. Short directory
// names ("go", "web", "api") collide with ordinary prose on any page.
const anbMinBareName = 5

// anbLocalPathRe matches home-rooted absolute paths in either written form.
var anbLocalPathRe = regexp.MustCompile(`(?:~|/Users/[A-Za-z0-9._-]+)/[A-Za-z0-9._-]+(?:/[A-Za-z0-9._-]+)*`)

// anbInventoryRoots are the directories whose child names are treated as local
// names. Overridable so tests can point at a fixture tree.
var anbInventoryRoots = anbDefaultRoots

func anbDefaultRoots() []string {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil
	}
	return []string{
		filepath.Join(home, "workshop", "stations"),
		filepath.Join(home, ".claude", "skills"),
		filepath.Join(home, "workshop", ".worktrees"),
	}
}

// anbTarget describes what this Artifact call is about to push to claude.ai.
type anbTarget struct {
	noun    string
	isAsset bool
}

// anbTargetFor maps the tool's action to a scan target. Actions that publish
// nothing (read, list, watch, the asset-management verbs) are not scanned at
// all — running the scan there produced a report labelled "the page you are
// about to publish" for something that was neither.
func anbTargetFor(action string) (anbTarget, bool) {
	switch action {
	case "", "publish":
		return anbTarget{noun: "這份要發布的頁面"}, true
	case "upload_asset":
		return anbTarget{noun: "這個要上傳到 artifact 的檔案", isAsset: true}, true
	}
	return anbTarget{}, false
}

// anbFile is the outcome of one capped read. The three "found but not read"
// states are distinct from "not found" on purpose: only the latter is silent.
type anbFile struct {
	content  string
	size     int64
	found    bool
	oversize bool
	binary   bool
}

func anbReadCapped(path string) anbFile {
	info, err := os.Stat(path)
	// Mode().IsRegular() also excludes FIFOs and device nodes, whose Size() is
	// 0 and whose ReadFile blocks forever. This handler is registered Critical,
	// so nothing downstream would have timed it out: a named pipe passed as
	// file_path hung the whole hook process and every other handler's output
	// with it.
	if err != nil || !info.Mode().IsRegular() {
		return anbFile{}
	}
	if info.Size() > anbMaxFileBytes {
		return anbFile{size: info.Size(), found: true, oversize: true}
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return anbFile{}
	}
	if bytes.IndexByte(raw, 0) >= 0 {
		return anbFile{size: info.Size(), found: true, binary: true}
	}
	return anbFile{content: string(raw), size: info.Size(), found: true}
}

func anbLocalPaths(content string) []string {
	return anbDedupe(anbLocalPathRe.FindAllString(content, -1))
}

// anbInventoryHits reports local directory names that appear in the content as
// a standalone token, in two tiers.
//
// Compound names (hyphen, underscore, or a digit) are matched case-insensitively
// — "Hook-Observatory" in a title is the same reference as the lowercase form,
// and a compound name colliding with English prose is close to impossible.
//
// Single-word names are the opposite problem: a real inventory holds dozens of
// ordinary English words (capture, finance, wizard, playground, blueprint), and
// matching them bare turned an unrelated page into a five-name report with zero
// true positives. They are only listed once the page has already produced some
// other local evidence — a home-rooted path or a compound name — where they
// enrich a report that was already warranted instead of manufacturing one.
//
// ponytail: corroboration rule, swap for a per-name English-word check if a
// bare single-word mention on an otherwise clean page turns out to matter.
func anbInventoryHits(content string, corroborated bool) []string {
	lower := strings.ToLower(content)
	var compound, single []string
	for _, name := range anbLocalNames() {
		if len([]rune(name)) < anbMinBareName {
			continue
		}
		if anbIsCompoundName(name) {
			if anbContainsToken(lower, strings.ToLower(name)) {
				compound = append(compound, name)
			}
			continue
		}
		if anbContainsToken(content, name) {
			single = append(single, name)
		}
	}

	hits := compound
	if corroborated || len(compound) > 0 {
		hits = append(hits, single...)
	}
	sort.Strings(hits)
	return anbDedupe(hits)
}

// anbIsCompoundName reports whether a name is distinctive enough to survive a
// case-insensitive match without colliding with English prose.
func anbIsCompoundName(name string) bool {
	return strings.ContainsAny(name, "-_") || strings.ContainsAny(name, "0123456789")
}

// anbLocalNames walks the inventory roots one level deep, plus a second level
// under .worktrees (branch dirs are nested as <type>/<name>).
func anbLocalNames() []string {
	var names []string
	for _, root := range anbInventoryRoots() {
		entries, err := os.ReadDir(root)
		if err != nil {
			continue // fail-open: a missing root just contributes nothing
		}
		for _, e := range entries {
			if !e.IsDir() || strings.HasPrefix(e.Name(), ".") {
				continue
			}
			names = append(names, e.Name())
			if filepath.Base(root) != ".worktrees" {
				continue
			}
			nested, err := os.ReadDir(filepath.Join(root, e.Name()))
			if err != nil {
				continue
			}
			for _, n := range nested {
				if n.IsDir() && !strings.HasPrefix(n.Name(), ".") {
					names = append(names, n.Name())
				}
			}
		}
	}
	return names
}

// anbContainsToken reports whether name occurs bounded by non-identifier
// characters, so "vault" does not match inside "memvault".
func anbContainsToken(content, name string) bool {
	for i := 0; ; {
		idx := strings.Index(content[i:], name)
		if idx < 0 {
			return false
		}
		start := i + idx
		end := start + len(name)
		if !anbIsNameByte(content, start-1) && !anbIsNameByte(content, end) {
			return true
		}
		i = start + 1
	}
}

func anbIsNameByte(s string, i int) bool {
	if i < 0 || i >= len(s) {
		return false
	}
	c := s[i]
	return c == '-' || c == '_' ||
		(c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9')
}

func anbMessage(target anbTarget, paths, names, notes []string) string {
	var sb strings.Builder
	for _, n := range notes {
		sb.WriteString(n)
		sb.WriteString("\n")
	}
	if len(paths) == 0 && len(names) == 0 {
		sb.WriteString("  title / description / label 已檢查，未出現本機名稱。")
		return sb.String()
	}
	sb.WriteString("📤 " + target.noun + "提到下列本機名稱（純列舉，本 handler 不判斷敏感與否）：")
	if len(paths) > 0 {
		sb.WriteString("\n  路徑：")
		sb.WriteString(anbJoinCapped(paths))
	}
	if len(names) > 0 {
		sb.WriteString("\n  本機目錄名：")
		sb.WriteString(anbJoinCapped(names))
	}
	sb.WriteString("\n  發布後這些字串對每個瀏覽者可見——由你決定要不要改寫。")
	return sb.String()
}

func anbJoinCapped(items []string) string {
	if len(items) <= anbMaxReported {
		return strings.Join(items, ", ")
	}
	return strings.Join(items[:anbMaxReported], ", ") +
		", ... 另有 " + itoa(len(items)-anbMaxReported) + " 項"
}

func anbHumanBytes(n int64) string {
	const mb = 1 << 20
	return strconv.FormatFloat(float64(n)/mb, 'f', 1, 64) + " MB"
}

func anbDedupe(items []string) []string {
	seen := make(map[string]bool, len(items))
	out := make([]string, 0, len(items))
	for _, it := range items {
		if seen[it] {
			continue
		}
		seen[it] = true
		out = append(out, it)
	}
	return out
}
