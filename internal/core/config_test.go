package core

import (
	"os"
	"path/filepath"
	"testing"
)

func TestDeepMerge(t *testing.T) {
	base := map[string]any{
		"handlers": map[string]any{
			"core": map[string]any{"bash_safety": true, "observability": true},
		},
		"port": 10100,
	}
	override := map[string]any{
		"handlers": map[string]any{
			"core": map[string]any{"bash_safety": false},
		},
	}
	merged := deepMerge(base, override)

	handlers := merged["handlers"].(map[string]any)
	core := handlers["core"].(map[string]any)
	if core["bash_safety"] != false {
		t.Errorf("override should win for bash_safety, got %v", core["bash_safety"])
	}
	if core["observability"] != true {
		t.Errorf("base should survive for observability, got %v", core["observability"])
	}
	if merged["port"] != 10100 {
		t.Errorf("base port should survive, got %v", merged["port"])
	}
}

func TestExpandUser(t *testing.T) {
	home, _ := filepath.Abs(expandUser("~"))
	if home == "~" {
		t.Fatal("expand(~) should resolve to home")
	}
	if got := expandUser("/absolute/path"); got != "/absolute/path" {
		t.Errorf("absolute path should not be expanded: %s", got)
	}
	if got := expandUser("relative/path"); got != "relative/path" {
		t.Errorf("relative without ~ should not be expanded: %s", got)
	}
}

func TestIsHandlerEnabledDefault(t *testing.T) {
	c := &Config{data: map[string]any{}}
	if !c.IsHandlerEnabled("unknown_handler") {
		t.Error("unknown handlers should default to enabled")
	}
}

func TestIsHandlerEnabledExplicit(t *testing.T) {
	c := &Config{data: map[string]any{
		"handlers": map[string]any{
			"core": map[string]any{"bash_safety": true, "rtk_rewrite": false},
		},
	}}
	if !c.IsHandlerEnabled("bash_safety") {
		t.Error("bash_safety should be enabled")
	}
	if c.IsHandlerEnabled("rtk_rewrite") {
		t.Error("rtk_rewrite should be disabled")
	}
}

func TestConfigRootAndShippedDefaults(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("HOOK_OBSERVATORY_ROOT", "")
	t.Setenv("HOOK_DISPATCHER_ROOT", "")

	// An install with no source tree: the owner-only integrations must stay off.
	if got, want := ObservatoryRoot(), filepath.Join(home, ".hook-observatory"); got != want {
		t.Errorf("root = %s, want %s", got, want)
	}
	c := loadConfig()
	for _, off := range []string{"external", "telemetry", "notify", "relay", "sentinel_notify", "pm_autopilot"} {
		if c.IsHandlerEnabled(off) {
			t.Errorf("%s is on without any config file", off)
		}
	}
	if !c.IsHandlerEnabled("safety") {
		t.Error("safety is off without any config file")
	}

	// config.yaml there is read on top of the defaults in the binary.
	if err := os.MkdirAll(ObservatoryRoot(), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ObservatoryRoot(), "config.yaml"), []byte("handlers:\n  integrations:\n    notify: true\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	c = loadConfig()
	if !c.IsHandlerEnabled("notify") || c.IsHandlerEnabled("external") {
		t.Error("config.yaml should turn on notify and nothing else")
	}

	// The monorepo checkout keeps winning where it exists, and the variable wins over both.
	mono := filepath.Join(home, "workshop", "stations", "hook-observatory")
	if err := os.MkdirAll(mono, 0o755); err != nil {
		t.Fatal(err)
	}
	if ObservatoryRoot() != mono {
		t.Errorf("root = %s, want the monorepo", ObservatoryRoot())
	}
	t.Setenv("HOOK_OBSERVATORY_ROOT", "~/elsewhere")
	if got := ObservatoryRoot(); got != filepath.Join(home, "elsewhere") {
		t.Errorf("root = %s, want the variable", got)
	}
}
