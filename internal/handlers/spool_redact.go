package handlers

import (
	"crypto/sha256"
	"encoding/hex"
	"regexp"
)

type spoolShape struct {
	label string
	re    *regexp.Regexp
}

// Shapes follow libs/sdk-client/sdk_client/session_redactor.py PATTERNS.
var spoolShapes = []spoolShape{
	// Also catch a key glued to the preceding tool output at the cap boundary.
	{"anthropic", regexp.MustCompile(`sk-ant-[A-Za-z0-9_-]{20,}`)},
	{"openai", regexp.MustCompile(`\bsk-[A-Za-z0-9_-]{20,}`)},
	{"github", regexp.MustCompile(`\bgh[pousr]_[A-Za-z0-9_]{30,}`)},
	{"github_pat", regexp.MustCompile(`\bgithub_pat_[A-Za-z0-9_]{40,}`)},
	{"pypi", regexp.MustCompile(`\bpypi-[A-Za-z0-9_-]{16,}`)},
	{"huggingface", regexp.MustCompile(`\bhf_[A-Za-z0-9]{30,}`)},
	{"aws", regexp.MustCompile(`AKIA[0-9A-Z]{16}`)},
	{"slack", regexp.MustCompile(`xox[baprs]-[A-Za-z0-9-]{10,}`)},
	{"private_key", regexp.MustCompile(`-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----[\s\S]*?(?:-----END [A-Z0-9 ]*PRIVATE KEY-----|$)`)},
}

var spoolBearer = regexp.MustCompile(`(?i)(bearer\s+)[A-Za-z0-9._~+/-]{20,}=*`)
var spoolURLPassword = regexp.MustCompile(`(://[^:@/\s]+:)[^@\s/'"]{1,128}(@)`)

func redactSpoolString(s string, fps map[string]string) string {
	s = reSecretsCandidate.ReplaceAllStringFunc(s, func(token string) string {
		sum := sha256.Sum256([]byte(token))
		if name, ok := fps[hex.EncodeToString(sum[:])]; ok {
			return "[REDACTED:" + name + "]"
		}
		return token
	})
	for _, shape := range spoolShapes {
		s = shape.re.ReplaceAllString(s, "[REDACTED:"+shape.label+"]")
	}
	s = spoolBearer.ReplaceAllString(s, "${1}[REDACTED:bearer]")
	return spoolURLPassword.ReplaceAllString(s, "${1}[REDACTED:url_password]${2}")
}

func redactSpoolValues(v any, fps map[string]string) any {
	switch t := v.(type) {
	case string:
		return redactSpoolString(t, fps)
	case map[string]any:
		for k, val := range t {
			t[k] = redactSpoolValues(val, fps)
		}
		return t
	case []any:
		for i, val := range t {
			t[i] = redactSpoolValues(val, fps)
		}
		return t
	default:
		return v
	}
}
