package textutil

import (
	"testing"
	"unicode/utf8"
)

func TestClipBytes(t *testing.T) {
	for _, tc := range []struct {
		name string
		s    string
		max  int
		want string
	}{
		{"ascii", "abcdef", 3, "abc"},
		{"cjk", "ab中cd", 4, "ab"},
		{"emoji", "ab🙂cd", 5, "ab"},
		{"zero", "abc", 0, ""},
		{"negative", "abc", -1, ""},
		{"short", "中文", 7, "中文"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := ClipBytes(tc.s, tc.max)
			if got != tc.want || !utf8.ValidString(got) || (tc.max >= 0 && len(got) > tc.max) {
				t.Fatalf("ClipBytes(%q, %d) = %q, want %q", tc.s, tc.max, got, tc.want)
			}
		})
	}
}

func TestTailBytes(t *testing.T) {
	for _, tc := range []struct {
		name string
		s    string
		max  int
		want string
	}{
		{"ascii", "abcdef", 3, "def"},
		{"cjk", "ab中cd", 4, "cd"},
		{"emoji", "ab🙂cd", 5, "cd"},
		{"zero", "abc", 0, ""},
		{"negative", "abc", -1, ""},
		{"short", "中文", 7, "中文"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := TailBytes(tc.s, tc.max)
			if got != tc.want || !utf8.ValidString(got) || (tc.max >= 0 && len(got) > tc.max) {
				t.Fatalf("TailBytes(%q, %d) = %q, want %q", tc.s, tc.max, got, tc.want)
			}
		})
	}
}
