package voicenotify

import (
	"bufio"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"testing"
)

// fakePlayer serves one connection on a temp socket, records the request and
// answers with each of replies in order, then closes.
func fakePlayer(t *testing.T, replies ...string) (sock string, got chan map[string]any) {
	t.Helper()
	sock = filepath.Join(shortDir(t), "p.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	got = make(chan map[string]any, 1)
	go func() {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		line, _ := bufio.NewReader(c).ReadString('\n')
		var m map[string]any
		_ = json.Unmarshal([]byte(line), &m)
		got <- m
		for _, r := range replies {
			_, _ = c.Write([]byte(r + "\n"))
		}
	}()
	return sock, got
}

// shortDir keeps socket paths under the 104-byte sun_path limit, which
// t.TempDir() on macOS exceeds.
func shortDir(t *testing.T) string {
	d, err := os.MkdirTemp("/tmp", "vp")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(d) })
	return d
}

func withSocket(t *testing.T, sock string) {
	old := playerSocket
	playerSocket = sock
	t.Cleanup(func() { playerSocket = old })
}

func TestPlayViaPlayer(t *testing.T) {
	cases := []struct {
		name    string
		replies []string
		want    bool // true = played (or started), caller must not replay
	}{
		{"played", []string{"playing", "ok"}, true},
		{"cannot open → fall back", []string{"err open: no such file"}, false},
		{"cannot start → fall back", []string{"err play() returned false"}, false},
		{"bad request → fall back", []string{"err bad request"}, false},
		{"gone before starting → fall back", nil, false},
		{"timed out mid-play → no replay", []string{"playing", "err timeout"}, true},
		{"gone mid-play → no replay", []string{"playing"}, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			sock, got := fakePlayer(t, c.replies...)
			withSocket(t, sock)
			if r := playViaPlayer("/tmp/x.mp3", "0.25"); r != c.want {
				t.Fatalf("playViaPlayer = %v, want %v", r, c.want)
			}
			m := <-got
			if m["path"] != "/tmp/x.mp3" || m["vol"] != 0.25 {
				t.Fatalf("request = %v", m)
			}
		})
	}
}

func TestPlayViaPlayerNonFiniteVolume(t *testing.T) {
	for _, vol := range []string{"NaN", "Inf", "-Inf"} {
		sock, got := fakePlayer(t, "playing", "ok")
		withSocket(t, sock)
		if !playViaPlayer("/tmp/x.mp3", vol) {
			t.Fatalf("vol %q: request should still be sent with a default volume", vol)
		}
		if m := <-got; m["vol"] != 0.3 {
			t.Fatalf("vol %q: sent %v, want 0.3", vol, m["vol"])
		}
	}
}

func TestPlayViaPlayerUnreachable(t *testing.T) {
	withSocket(t, filepath.Join(shortDir(t), "absent.sock"))
	if playViaPlayer("/tmp/x.mp3", "0.3") {
		t.Fatal("unreachable player must report false so the caller falls back")
	}
}
