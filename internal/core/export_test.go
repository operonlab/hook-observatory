package core

// RegisteredModuleNames returns the set of non-empty ModuleNames currently in
// the registry.
//
// Test-only seam: the registry is unexported, but the handler parity test that
// reads it has to live in package core_test — it needs the init()
// registrations from internal/handlers, and internal/handlers imports this
// package, so an in-package test file importing it would be an import cycle.
//
// Empty ModuleNames are skipped here because dispatcher.go:202 exempts them
// from the enable check — which is exactly why they are NOT safe to ignore.
// UnnamedRegistrations() reports them separately so the parity test can fail on
// them instead of silently excluding them from the comparison.
func RegisteredModuleNames() map[string]bool {
	regMu.Lock()
	defer regMu.Unlock()
	out := make(map[string]bool)
	for _, entries := range registry {
		for _, e := range entries {
			if e.ModuleName != "" {
				out[e.ModuleName] = true
			}
		}
	}
	return out
}

// UnnamedRegistrations counts, per event type, the entries whose ModuleName is
// empty. Such a handler clears dispatcher.go:202's guard unconditionally, so it
// is permanently on with no config switch — the same defect the parity test
// exists to catch, arriving by omission rather than by a missing YAML line.
func UnnamedRegistrations() map[string]int {
	regMu.Lock()
	defer regMu.Unlock()
	out := make(map[string]int)
	for eventType, entries := range registry {
		for _, e := range entries {
			if e.ModuleName == "" {
				out[eventType]++
			}
		}
	}
	return out
}
