package handlers

// id_discipline.go — the chokepoint for the one id rule that has no correct
// exception: never truncate a UUID v7.
//
// WHY A HOOK AND NOT THE PYTEST GATE
// ----------------------------------
// core/tests/memvault/test_id_generation_is_v7.py is a thorough check of id
// discipline, and nothing makes anyone run it. There is no CI workflow in this
// repo (measured: .github/workflows is absent) and `make check` is itself
// manual, so pointing `make check` at pytest would only move the same defect one
// level down. Per measurement-discipline §9 a check with no path that must pass
// through it has not landed — it is an SDK, not a gate.
//
// PostToolUse on Edit|Write is a path that already exists and that every
// authored line goes through. So this handler carries the rule to where the
// writing happens.
//
// WHAT IT CARRIES, AND WHAT IT DELIBERATELY DOES NOT
// --------------------------------------------------
// Only the hard half: a sliced v7. That half needs no allowlist (there is no
// correct instance), no repo context, no venv and no imports, which is exactly
// what makes it cheap enough to sit on every edit.
//
// The other half of the pytest gate — every non-v7 mint written down with a
// reason — stays in pytest on purpose. Enforcing it here would stop an author
// mid-edit and demand they go update a Python allowlist, on a finding whose
// worst case is an undocumented uuid4 rather than a production collision. That
// is how a gate teaches people to route around it.
//
// The scopes are complementary rather than nested:
//
//	pytest gate  core/src only          both halves
//	this handler every edited .py file  the hard half only
//
// The directories the pytest gate structurally cannot reach — libs/, mcp/,
// stations/, schedules/ — are where the one real id incident on this branch
// happened (a module-level `from uuid_utils import uuid7` broke the whole
// agentctl CLI at startup). Those are covered here.
//
// TypeScript is NOT covered, and that is a finding rather than an omission:
// `crypto.randomUUID()` mints a dashed v4, whose leading bits are entropy, so
// slicing it is safe. There is no uuid7 in workbench to truncate. A checker for
// a hazard that cannot occur is decoration.
//
// WHY IT WARNS INSTEAD OF BLOCKING
// --------------------------------
// PostToolUse fires after the write, so blocking cannot prevent the edit — it
// can only argue with it. What actually fixes the file is the model reading the
// finding and editing again, which is what ModelContext delivers. And the
// detector is a masked-source scan, not a Python parser: a warning that is wrong
// costs one line of noise, whereas a block that is wrong costs a bypass, and a
// bypassed gate is worth less than no gate.

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/joneshong/hook-observatory/internal/core"
	"github.com/joneshong/hook-observatory/internal/textutil"
)

func init() {
	// Critical: a deferrable handler is silently skipped once the 5s budget is
	// spent, and a check that reports nothing when it did not run is
	// indistinguishable from a check that found nothing. secrets_guard is
	// Critical for the same reason. The budget exemption is affordable because
	// the common path is one file read and one substring test — see
	// TestIDDisciplineCostPerEdit.
	//
	// ModuleName reuses the existing "safety" switch rather than adding a new
	// one: internal/core/handler_parity_test.go caps distinct module names at 15
	// and that budget is currently full, so a new name would be a proposal to
	// raise it. This handler is the same kind of thing as the commit gate and
	// the secret scanner already grouped under "safety".
	core.Register("PostToolUse", core.Entry{
		Matcher:    "Edit|Write",
		Handler:    idDisciplineHandle,
		Critical:   true,
		ModuleName: "safety",
	})
}

// idDisciplineMaxBytes bounds the work a single edit can cause. A generated or
// vendored file megabytes long is not where this hazard is authored, and an
// unbounded read sits on a Critical path.
const idDisciplineMaxBytes = 2 << 20 // 2 MiB

// idDisciplineSkipDirs are trees whose contents nobody here authors.
//
// `.worktrees` is deliberately ABSENT, unlike auto_format.go's list. Every
// non-trivial change in this project is made in a worktree (rules/
// git-workflow.md makes that the default), so skipping them would switch the
// gate off in the one place the writing happens.
var idDisciplineSkipDirs = map[string]struct{}{
	"node_modules":  {},
	".git":          {},
	"__pycache__":   {},
	".venv":         {},
	"venv":          {},
	"site-packages": {},
	"dist":          {},
	"build":         {},
	"vendor":        {},
}

func idDisciplineHandle(_, toolName string, toolInput map[string]any, _ string) core.HookResult {
	if toolName != "Edit" && toolName != "Write" {
		return core.Allow()
	}
	rawPath, _ := toolInput["file_path"].(string)
	if rawPath == "" {
		return core.Allow()
	}

	path, err := filepath.Abs(rawPath)
	if err != nil {
		return core.Allow() // cannot tell where this is → say nothing
	}
	if !idDisciplineIsScannable(path) {
		return core.Allow()
	}

	info, err := os.Stat(path)
	if err != nil || info.IsDir() || info.Size() > idDisciplineMaxBytes {
		return core.Allow() // gone, a directory, or too big to be worth it
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return core.Allow() // unreadable is "unknown", and unknown does not warn
	}
	source := string(data)

	// The pre-filter, and the reason this is affordable on every edit: a file
	// with no uuid7 in it anywhere cannot contain a truncated one, and that is
	// almost every file ever edited. Everything below this line is rare.
	if !strings.Contains(source, "uuid7") {
		return core.Allow()
	}

	sites := idDisciplineScan(source)
	if len(sites) == 0 {
		return core.Allow()
	}

	rel := idDisciplineDisplayPath(path)
	return core.HookResult{
		Message: core.Notice{
			Tag:    "id-discipline",
			Level:  core.LevelAlert,
			Scope:  filepath.Base(path),
			Head:   fmt.Sprintf("%d 處截斷的 UUID v7", len(sites)),
			Detail: idDisciplineLineList(sites),
			Action: "改成 uuid4().hex[:n]（要短）或 uuid7().hex 全長（要可排序）",
		}.Render(),
		MessageLevel: core.LevelAlert,
		ModelContext: idDisciplineReport(rel, sites),
	}
}

// idDisciplineIsScannable applies the two exclusions that decide this handler's
// false-positive rate.
//
// Measured 2026-08-28 across the whole repo: the ONLY two files containing the
// hazardous text are core/tests/memvault/test_id_generation_is_v7.py, whose
// fixtures spell it out on purpose, and .claude/rules/conventions.md, which
// documents it in prose. Both are the anti-hazard material. Without these two
// exclusions this handler's first act would be to cry wolf at the very
// documents that exist to prevent the hazard, and a gate that opens by being
// wrong does not get a second hearing.
//
// The test-file rule matches the pytest gate's _is_test_file deliberately, so
// the two agree on what is production code instead of drifting apart.
func idDisciplineIsScannable(path string) bool {
	if strings.ToLower(filepath.Ext(path)) != ".py" {
		return false
	}
	base := filepath.Base(path)
	if strings.HasPrefix(base, "test_") || base == "conftest.py" {
		return false
	}
	for _, seg := range strings.Split(filepath.ToSlash(path), "/") {
		if seg == "tests" {
			return false
		}
		if _, skip := idDisciplineSkipDirs[seg]; skip {
			return false
		}
	}
	return true
}

// idDisciplineDisplayPath trims the path to something a reader can place,
// falling back to the absolute path rather than guessing.
func idDisciplineDisplayPath(path string) string {
	slashed := filepath.ToSlash(path)
	for _, anchor := range []string{"/core/", "/libs/", "/mcp/", "/stations/", "/schedules/", "/bridges/"} {
		if i := strings.LastIndex(slashed, anchor); i >= 0 {
			return slashed[i+1:]
		}
	}
	return slashed
}

// ---------------------------------------------------------------------------
// The detector
// ---------------------------------------------------------------------------

// idTruncSite is one place a v7 value is sliced.
type idTruncSite struct {
	Line    int
	Snippet string
	Form    string // which shape matched, so the report can be specific
}

var (
	// A v7 factory call whose .hex is immediately sliced: uuid7().hex[:12],
	// uuid_utils.uuid7().hex[0:8]. The optional dotted prefix covers the
	// `import uuid_utils as u` spelling; the captured name is what gets checked
	// against the factory set, so an alias is matched by what it is bound to.
	reIDHexSlice = regexp.MustCompile(`(?:\b\w+\s*\.\s*)?\b(\w+)\s*\(\s*\)\s*\.\s*hex\s*\[\s*\d*\s*:`)

	// str(uuid7())[:8] — the dashed form, sliced.
	reIDStrSlice = regexp.MustCompile(`\bstr\s*\(\s*(?:\b\w+\s*\.\s*)?\b(\w+)\s*\(\s*\)\s*\)\s*\[\s*\d*\s*:`)

	// Any name being sliced, checked against the names known to hold a v7.
	reIDNameSlice = regexp.MustCompile(`\b(\w+)\s*\[\s*\d*\s*:`)

	// One hop of dataflow: `raw = uuid7().hex` (optionally annotated) makes
	// `raw` a v7 holder, so a later `raw[:12]` is the same hazard written in two
	// statements. The pytest gate's _IdVisitor tracks exactly this one hop.
	reIDAssign = regexp.MustCompile(`(?m)^\s*(\w+)\s*(?::[^=\n]*)?=\s*([^\n]*)$`)

	// A call to a v7 factory anywhere in an expression.
	reIDFactoryCall = regexp.MustCompile(`(?:\b\w+\s*\.\s*)?\b(\w+)\s*\(`)

	// `from uuid_utils import uuid7 as mint` — the alias form that made the
	// first version of the pytest gate ornamental, in its Python-import shape.
	reIDUUIDUtilsImport = regexp.MustCompile(`(?m)^\s*from\s+uuid_utils\s+import\s+([^\n#]+)`)
	reIDImportAlias     = regexp.MustCompile(`\buuid7\s+as\s+(\w+)`)
)

// idDisciplineScan returns every truncated-v7 site in Python source.
//
// KNOWN HOLES, stated rather than left to be discovered from a green:
//   - Truncation laundered through a helper (`_uuid7_hex()[:12]`) needs
//     interprocedural analysis. The pytest gate documents the same hole; for the
//     one place it would matter most, a model column default, that gate's PART 2
//     closes it behaviourally.
//   - An alias bound by anything other than `from uuid_utils import uuid7 as X`
//     (a reassignment, a re-export) is not resolved.
//
// Both holes fail toward silence. That is the acceptable direction here only
// because this handler is the second reader of core/src, not the only one.
func idDisciplineScan(source string) []idTruncSite {
	masked := idDisciplineMask(source)

	factories := map[string]struct{}{"uuid7": {}}
	for _, m := range reIDUUIDUtilsImport.FindAllStringSubmatch(masked, -1) {
		for _, alias := range reIDImportAlias.FindAllStringSubmatch(m[1], -1) {
			factories[alias[1]] = struct{}{}
		}
	}

	// Names holding a v7 value, from one hop of assignment.
	v7Names := map[string]struct{}{}
	for _, m := range reIDAssign.FindAllStringSubmatch(masked, -1) {
		for _, call := range reIDFactoryCall.FindAllStringSubmatch(m[2], -1) {
			if _, ok := factories[call[1]]; ok {
				v7Names[m[1]] = struct{}{}
				break
			}
		}
	}

	lines := strings.Split(source, "\n")
	byLine := map[int]idTruncSite{}

	record := func(offset int, form string) {
		line := 1 + strings.Count(masked[:offset], "\n")
		if _, seen := byLine[line]; seen {
			return
		}
		snippet := ""
		if line-1 < len(lines) {
			snippet = strings.TrimSpace(lines[line-1])
		}
		if len(snippet) > 120 {
			snippet = textutil.ClipBytes(snippet, 120)
		}
		byLine[line] = idTruncSite{Line: line, Snippet: snippet, Form: form}
	}

	scan := func(re *regexp.Regexp, form string, allowed map[string]struct{}) {
		for _, loc := range re.FindAllStringSubmatchIndex(masked, -1) {
			name := masked[loc[2]:loc[3]]
			if _, ok := allowed[name]; ok {
				record(loc[0], form)
			}
		}
	}

	scan(reIDHexSlice, "uuid7().hex[:n]", factories)
	scan(reIDStrSlice, "str(uuid7())[:n]", factories)
	scan(reIDNameSlice, "a name assigned from uuid7(), then sliced", v7Names)

	out := make([]idTruncSite, 0, len(byLine))
	for _, site := range byLine {
		out = append(out, site)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Line < out[j].Line })
	return out
}

// idDisciplineMask blanks out Python comments and string literals, preserving
// byte offsets and newlines so line numbers survive.
//
// This is what separates the construct from prose about the construct. The
// files most likely to write `uuid7().hex[:12]` inside a comment are the ones
// warning against it — this very branch adds two — and flagging those is how a
// checker earns a reputation for being wrong.
//
// f-strings are masked only OUTSIDE their braces. `f"tmp-{uuid7().hex[:8]}.txt"`
// is a string literal that contains live code, and it is the exact shape the
// RLM temp filenames take, so masking it wholesale would blind the detector to
// the most plausible real instance.
func idDisciplineMask(src string) string {
	out := []byte(src)
	n := len(src)
	blank := func(i int) {
		if src[i] != '\n' {
			out[i] = ' '
		}
	}

	for i := 0; i < n; {
		c := src[i]
		if c == '#' {
			for i < n && src[i] != '\n' {
				out[i] = ' '
				i++
			}
			continue
		}
		if c != '\'' && c != '"' {
			i++
			continue
		}

		isF := idDisciplineHasFPrefix(src, i)
		quote := c
		delim := 1
		if i+2 < n && src[i+1] == quote && src[i+2] == quote {
			delim = 3
		}
		for k := 0; k < delim; k++ {
			blank(i)
			i++
		}

		depth := 0 // f-string brace nesting; > 0 means "this is code, leave it"
		for i < n {
			ch := src[i]
			if ch == '\\' {
				blank(i)
				i++
				if i < n {
					blank(i)
					i++
				}
				continue
			}
			if isF {
				switch ch {
				case '{':
					// `{{` is a literal brace, not an expression.
					if i+1 < n && src[i+1] == '{' {
						blank(i)
						blank(i + 1)
						i += 2
						continue
					}
					blank(i)
					depth++
					i++
					continue
				case '}':
					if depth > 0 {
						depth--
					}
					blank(i)
					i++
					continue
				}
			}
			if depth == 0 && ch == quote {
				if delim == 1 {
					blank(i)
					i++
					break
				}
				if i+2 < n && src[i+1] == quote && src[i+2] == quote {
					blank(i)
					blank(i + 1)
					blank(i + 2)
					i += 3
					break
				}
			}
			// An unterminated single-quoted string ends at the newline; without
			// this a stray quote would swallow the rest of the file and the scan
			// would report clean.
			if delim == 1 && ch == '\n' {
				break
			}
			if depth == 0 {
				blank(i)
			}
			i++
		}
	}
	return string(out)
}

// idDisciplineHasFPrefix reports whether the quote at i opens an f-string,
// looking back over at most the two prefix letters Python allows (f, rf, fr).
func idDisciplineHasFPrefix(src string, i int) bool {
	start := i
	for start > 0 && i-start < 2 && idDisciplineIsPrefixLetter(src[start-1]) {
		start--
	}
	if start == i {
		return false
	}
	if start > 0 && idDisciplineIsIdentChar(src[start-1]) {
		return false // part of a longer identifier, not a string prefix
	}
	for j := start; j < i; j++ {
		if src[j] == 'f' || src[j] == 'F' {
			return true
		}
	}
	return false
}

func idDisciplineIsPrefixLetter(c byte) bool {
	switch c {
	case 'f', 'F', 'r', 'R', 'b', 'B', 'u', 'U':
		return true
	}
	return false
}

func idDisciplineIsIdentChar(c byte) bool {
	return c == '_' ||
		(c >= 'a' && c <= 'z') ||
		(c >= 'A' && c <= 'Z') ||
		(c >= '0' && c <= '9')
}

// ---------------------------------------------------------------------------
// Reporting
// ---------------------------------------------------------------------------

func idDisciplineLineList(sites []idTruncSite) string {
	shown := sites
	rest := 0
	if len(shown) > 3 {
		shown, rest = shown[:3], len(shown)-3
	}
	parts := make([]string, len(shown))
	for i, s := range shown {
		parts[i] = fmt.Sprintf("L%d", s.Line)
	}
	out := strings.Join(parts, ", ")
	if rest > 0 {
		out += fmt.Sprintf(" +%d", rest)
	}
	return out
}

// idDisciplineReport is what reaches the model — the reader who can still fix
// the file. It names every site with file:line and the source line, because a
// warning that makes someone go hunting is a warning that gets deferred.
func idDisciplineReport(rel string, sites []idTruncSite) string {
	var b strings.Builder
	fmt.Fprintf(&b, "TRUNCATED UUID v7 — %d site(s) in %s\n\n", len(sites), rel)
	for _, s := range sites {
		fmt.Fprintf(&b, "  %s:%d  %s\n      matched: %s\n", rel, s.Line, s.Snippet, s.Form)
	}
	b.WriteString(
		"\nA UUID v7 carries a 48-bit millisecond timestamp in its FIRST 48 BITS, " +
			"so a slice of one holds no randomness at all. Measured, 1000 mints in a " +
			"tight loop:\n" +
			"      uuid7().hex[:12]  ->    1-2 distinct   (one per millisecond)\n" +
			"      uuid7().hex[:8]   ->      1 distinct   (constant for ~65 s)\n" +
			"      uuid4().hex[:12]  ->   1000 distinct\n\n" +
			"There is no allowlist for this. Pick one:\n\n" +
			"  (a) KEEP IT SHORT -> make it v4: `uuid.uuid4().hex[:12]`. v4 is the only " +
			"version whose leading bits are entropy, which is why the SSE event id, the " +
			"request id and the RLM temp filenames are v4 and stay v4.\n" +
			"  (b) KEEP IT v7 -> use all 32 characters: `uuid7().hex`, never a slice. " +
			"Sortability lives in the same prefix as the hazard.\n\n" +
			"Short id, or sortable id. Not both. See .claude/rules/conventions.md#ids.\n" +
			"This check reads the edited file only, and only for this one rule; the " +
			"allowlist half lives in core/tests/memvault/test_id_generation_is_v7.py.")
	return b.String()
}
