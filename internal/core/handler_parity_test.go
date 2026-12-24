package core_test

// Switch-panel parity between the handler registry and config.example.yaml.
//
// Config.IsHandlerEnabled defaults unknown names to true (config.go:124-136),
// so a registered handler with no config entry is silently ON and cannot be
// switched off from the panel — the gap is invisible unless something compares
// the two sets. The reverse direction matters too: an entry naming no handler
// is a switch wired to nothing (renamed or deleted handler), and flipping it
// looks like it worked.
//
// Test-only: no runtime change.

import (
	"os"
	"path/filepath"
	"sort"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/joneshong/hook-observatory/internal/core"

	// Handler packages self-register via init() — same wiring as
	// cmd/hook-observatory/main.go, so the set compared here is the one the
	// shipped binary builds.
	_ "github.com/joneshong/hook-observatory/internal/handlers"
)

// registeredModules is snapshotted at package init, before any test function
// runs. dispatcher_test.go (package core) calls core.Reset() and shares this
// test binary, so reading the registry from inside a test body would see
// whatever the last Reset left behind.
var registeredModules = core.RegisteredModuleNames()
var unnamedRegistrations = core.UnnamedRegistrations()

// handlerBudget caps how many distinct ModuleNames the dispatcher may carry.
//
// Nothing ever asked "does this need to be its own handler?", and the count
// drifted from a handful to 46 without a single decision recording it: 39
// arrived in three commits as a Python→Go port that carried the old layout over
// unexamined, then one more per incident, five of them in a single 48 hours.
// Each addition was locally reasonable; the total was nobody's call.
//
// This is that decision point. Raising the number is allowed — it just has to
// be deliberate, in a diff, with a reason. Lower it as groups get merged;
// treat a raise as a proposal that needs an answer to "why can this not extend
// an existing handler?".
//
// 15 → 16 for doc_swap. It could technically register under "safety", which
// already carries the bash blocklist, the secret scan and the commit gate — but
// that name is one switch. doc_swap enforces an authoring protocol (write
// .new → run the gate → mv) whose cost lands on every document edit, and it is
// the kind of thing an operator turns off for an afternoon of bulk editing.
// Folding it into "safety" means the only way to do that also disarms the
// rm -rf block, which is how a switch panel teaches people to leave everything
// on and route around the handler instead.
//
// 16 → 17 for caption_ship. The nearest existing group is deckcast (also a
// video ship gate), but deckcast ships disabled because it needs
// deckcast/gates/ship.py; folding caption_ship in would leave it off wherever
// deckcast is off. It also gates every mp4 handed to the owner, a cost an
// operator may switch off for an afternoon of draft previews without touching
// "safety" — the same reasoning as doc_swap.
const handlerBudget = 17

func TestHandlerCountStaysWithinBudget(t *testing.T) {
	if len(registeredModules) <= handlerBudget {
		return
	}
	names := make([]string, 0, len(registeredModules))
	for n := range registeredModules {
		names = append(names, n)
	}
	sort.Strings(names)
	t.Errorf(
		"%d handlers registered, budget is %d.\n"+
			"Before raising handlerBudget, answer: can this extend an existing handler instead?\n"+
			"If it genuinely cannot, raise the constant in the same commit and say why there.\nRegistered: %v",
		len(registeredModules), handlerBudget, names,
	)
}

// configuredHandlers maps each handlers.<category>.<name> key in
// config.example.yaml to every category it appears under. The value is a slice
// rather than a single category so a name listed twice stays visible — see
// TestNoHandlerNameAppearsInTwoCategories.
func configuredHandlers(t *testing.T) map[string][]string {
	t.Helper()
	// stations/hook-observatory/internal/core → station root is 2 levels up.
	path := filepath.Join("..", "..", "config.example.yaml")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v — a mis-pathed config must fail here, not pass vacuously", path, err)
	}
	var doc struct {
		Handlers map[string]map[string]bool `yaml:"handlers"`
	}
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("parse %s: %v", path, err)
	}
	out := map[string][]string{}
	for category, entries := range doc.Handlers {
		for name := range entries {
			out[name] = append(out[name], category)
		}
	}
	for name := range out {
		sort.Strings(out[name])
	}
	return out
}

func TestEveryRegisteredHandlerHasAConfigSwitch(t *testing.T) {
	configured := configuredHandlers(t)

	var missing []string
	for name := range registeredModules {
		if _, ok := configured[name]; !ok {
			missing = append(missing, name)
		}
	}
	sort.Strings(missing)

	for _, name := range missing {
		t.Errorf("handler %q is registered but has no handlers.<category>.%s entry in config.example.yaml — it runs silently (unknown names default to enabled) and cannot be switched off", name, name)
	}
}

func TestEveryConfigSwitchBacksARegisteredHandler(t *testing.T) {
	configured := configuredHandlers(t)

	var ghosts []string
	for name := range configured {
		if !registeredModules[name] {
			ghosts = append(ghosts, name)
		}
	}
	sort.Strings(ghosts)

	for _, name := range ghosts {
		t.Errorf("config.example.yaml handlers.%s.%s names no registered ModuleName — the switch is wired to nothing (handler renamed or removed?)", configured[name][0], name)
	}
}

// A handler that omits ModuleName entirely is the same defect as a missing YAML
// line, but arrives by omission: the two tests above compare name sets, and a
// nameless entry is in neither set, so both pass while the handler runs
// unswitchable.
func TestEveryRegistrationHasAModuleName(t *testing.T) {
	events := make([]string, 0, len(unnamedRegistrations))
	for eventType := range unnamedRegistrations {
		events = append(events, eventType)
	}
	sort.Strings(events)

	for _, eventType := range events {
		t.Errorf("%d registration(s) on %q have an empty ModuleName — dispatcher.go:202 exempts those from the enable check, so they are permanently on and invisible to the switch panel", unnamedRegistrations[eventType], eventType)
	}
}

// Config.IsHandlerEnabled scans the categories in Go map order and returns the
// first hit, so one name under two categories makes enable/disable depend on
// map iteration order — the same config can enable a handler on one run and
// disable it on the next.
func TestNoHandlerNameAppearsInTwoCategories(t *testing.T) {
	configured := configuredHandlers(t)

	var dupes []string
	for name, categories := range configured {
		if len(categories) > 1 {
			dupes = append(dupes, name)
		}
	}
	sort.Strings(dupes)

	for _, name := range dupes {
		t.Errorf("config.example.yaml lists %q under %v — IsHandlerEnabled returns whichever category Go's map iteration reaches first, so this handler's on/off state is nondeterministic", name, configured[name])
	}
}
