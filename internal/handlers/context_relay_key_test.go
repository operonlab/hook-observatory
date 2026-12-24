package handlers

import (
	"os"
	"path/filepath"
	"testing"
)

// crLocalKey embedded the literal "change-me-in-production" as its fallback,
// and SESSION_CHANNEL_KEY is absent from the hook environment, from
// ~/.secrets.zsh and from core/.env — so context_relay authenticated with the
// public default on every SessionStart and PreCompact.
//
// session_channel.go already resolved the same credential correctly: env
// first, then the 0600 secret file, empty if neither. Two copies of one lookup
// diverged, and the wrong one was the one nobody read.

func TestContextRelayKeyNeverReturnsPublicDefault(t *testing.T) {
	t.Setenv("SESSION_CHANNEL_KEY", "")
	// Point HOME at an empty dir so the secret file cannot be found either.
	t.Setenv("HOME", t.TempDir())

	got := crLocalKey()
	if got == "change-me-in-production" {
		t.Error("no key available must resolve to empty, never to the public default")
	}
	if got != "" {
		t.Errorf("no key available must resolve to empty; got %q", got)
	}
}

func TestContextRelayKeyReadsSecretFile(t *testing.T) {
	home := t.TempDir()
	dir := filepath.Join(home, ".session-channel")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "secret.key"), []byte("file-key\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SESSION_CHANNEL_KEY", "")
	t.Setenv("HOME", home)

	if got := crLocalKey(); got != "file-key" {
		t.Errorf("must read the 0600 secret file and trim it; got %q", got)
	}
}

func TestContextRelayKeyPrefersEnv(t *testing.T) {
	t.Setenv("SESSION_CHANNEL_KEY", "env-key")
	t.Setenv("HOME", t.TempDir())

	if got := crLocalKey(); got != "env-key" {
		t.Errorf("explicit env must win; got %q", got)
	}
}

// The two copies must not be able to drift apart again.
func TestContextRelayKeyMatchesSessionChannelResolution(t *testing.T) {
	home := t.TempDir()
	dir := filepath.Join(home, ".session-channel")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "secret.key"), []byte("shared-key"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SESSION_CHANNEL_KEY", "")
	t.Setenv("HOME", home)

	if crLocalKey() != sessionChannelLocalKeyValue() {
		t.Errorf("the two callers must resolve the same credential; got %q vs %q",
			crLocalKey(), sessionChannelLocalKeyValue())
	}
}
