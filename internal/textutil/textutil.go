// Package textutil keeps byte budgets while ensuring characters are never split.
package textutil

import "unicode/utf8"

// ClipBytes returns the longest prefix within max bytes ending at a rune boundary.
func ClipBytes(s string, max int) string {
	if max <= 0 {
		return ""
	}
	if len(s) <= max {
		return s
	}
	for max > 0 && !utf8.RuneStart(s[max]) {
		max--
	}
	return s[:max]
}

// TailBytes returns the longest suffix within max bytes starting at a rune boundary.
func TailBytes(s string, max int) string {
	if max <= 0 {
		return ""
	}
	if len(s) <= max {
		return s
	}
	start := len(s) - max
	for start < len(s) && !utf8.RuneStart(s[start]) {
		start++
	}
	return s[start:]
}
