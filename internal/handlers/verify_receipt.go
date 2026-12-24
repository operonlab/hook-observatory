package handlers

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/joneshong/hook-observatory/internal/core"
)

// Verification receipts (JonesHong/workshop#79). The legacy marker is one
// machine-wide file, so a concurrent session's commit can consume the marker
// another session just made. A receipt is named by a hash of what was
// verified — repo toplevel, HEAD, tracked diff — so sessions working on
// different content cannot touch each other's, and an edit after verifying
// changes the key instead of needing an mtime comparison. Nothing is shared or
// mutable, so nothing needs coordinating.
//
// var, not const, for the same reason as vcMarker: tests must not write here.
var vcReceiptDir = "/tmp/.claude-verified.d"

var vcDashC = regexp.MustCompile(`\s+-C\s+(\S+)`)
var vcCd = regexp.MustCompile(`\bcd\s+`)

func vcGatedRepos(command, rawInput string) ([]string, bool) {
	var payload struct {
		Cwd string `json:"cwd"`
	}
	_ = json.Unmarshal([]byte(rawInput), &payload)
	base := payload.Cwd
	cds := vcCd.FindAllStringIndex(command, -1)
	if len(cds) > 0 {
		match := reLeadingCd.FindStringSubmatchIndex(command)
		if len(cds) != 1 || match == nil || strings.TrimSpace(command[:match[0]]) != "" {
			return nil, false
		}
		base = expandHome(command[match[2]:match[3]])
	}
	var repos []string
	for _, loc := range reCommitGate.FindAllStringIndex(command, -1) {
		invocation := command[loc[0]:loc[1]]
		repo := base
		if strings.HasPrefix(invocation, "git") {
			options := vcDashC.FindAllStringSubmatch(invocation, -1)
			if len(options) > 1 {
				return nil, false
			}
			if len(options) == 1 {
				repo = expandHome(options[0][1])
				if !filepath.IsAbs(repo) {
					if base == "" {
						return nil, false
					}
					repo = filepath.Join(base, repo)
				}
			}
		}
		if repo == "" {
			return nil, false
		}
		repos = append(repos, repo)
	}
	return repos, true
}

// vcCommitRepos lists the repos the gated invocations write to. An ambiguous
// command falls back to the one repo it names first.
func vcCommitRepos(command, rawInput string) []string {
	if repos, ok := vcGatedRepos(command, rawInput); ok {
		return repos
	}
	return []string{ssResolveRepoDir(command, rawInput)}
}

func vcHasReceipts() bool {
	entries, err := os.ReadDir(vcReceiptDir)
	if err != nil {
		return false
	}
	for _, entry := range entries {
		if vcReceiptName(entry.Name()) && !entry.IsDir() {
			return true
		}
	}
	return false
}

type vcReceipt struct {
	Toplevel string `json:"toplevel"`
	Head     string `json:"head"`
	Created  string `json:"created"`
}

func vcReceiptKey(repo string) (toplevel, head, key string, err error) {
	run := func(step, dir string, args ...string) (string, error) {
		r := core.RunCmd(args, "", vcGitTimeout, dir)
		if r == nil {
			return "", fmt.Errorf("%s failed: git could not start", step)
		}
		if r.TimedOut {
			return "", fmt.Errorf("%s failed: git timed out", step)
		}
		if r.ExitCode != 0 {
			return "", fmt.Errorf("%s failed: git exit %d: %s", step, r.ExitCode, strings.TrimSpace(r.Stderr))
		}
		return r.Stdout, nil
	}
	out, err := run("rev-parse --show-toplevel", repo, "git", "rev-parse", "--show-toplevel")
	if err != nil {
		return "", "", "", err
	}
	toplevel = strings.TrimSpace(out)
	if toplevel == "" {
		return "", "", "", fmt.Errorf("rev-parse --show-toplevel failed: empty output")
	}
	out, err = run("rev-parse --verify HEAD", toplevel, "git", "rev-parse", "--verify", "HEAD")
	if err != nil {
		return "", "", "", err
	}
	head = strings.TrimSpace(out)
	if head == "" {
		return "", "", "", fmt.Errorf("rev-parse --verify HEAD failed: empty output")
	}
	// Untracked files are outside the existing marker's tracked-file check too.
	diff, err := run("diff HEAD", toplevel, "git", "diff", "HEAD", "--binary", "--no-ext-diff", "--no-textconv", "--no-color", "--no-renames")
	if err != nil {
		return "", "", "", err
	}
	sum := sha256.Sum256([]byte(toplevel + "\x00" + head + "\x00" + diff))
	return toplevel, head, hex.EncodeToString(sum[:]), nil
}

func VerifyMark(repo string) (receiptPath, toplevel, head, key string, err error) {
	toplevel, head, key, err = vcReceiptKey(repo)
	if err != nil {
		return "", "", "", "", err
	}
	if err = os.MkdirAll(vcReceiptDir, 0o700); err != nil {
		return "", "", "", "", err
	}
	var f *os.File
	f, err = os.CreateTemp(vcReceiptDir, ".receipt-*")
	if err != nil {
		return "", "", "", "", err
	}
	defer os.Remove(f.Name())
	body, err := json.Marshal(vcReceipt{toplevel, head, time.Now().UTC().Format(time.RFC3339)})
	if err == nil {
		_, err = f.Write(body)
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return "", "", "", "", err
	}
	receiptPath = filepath.Join(vcReceiptDir, key)
	if _, statErr := os.Stat(receiptPath); statErr == nil {
		// confidence_gate reads the mtime as "verified at"; re-verifying the same
		// content has to move it forward.
		now := time.Now()
		if err = os.Chtimes(receiptPath, now, now); err != nil {
			return "", "", "", "", err
		}
		return receiptPath, toplevel, head, key, nil
	} else if !os.IsNotExist(statErr) {
		return "", "", "", "", statErr
	}
	if err = os.Rename(f.Name(), receiptPath); err != nil {
		return "", "", "", "", err
	}
	return receiptPath, toplevel, head, key, nil
}

func vcReadReceiptToplevel(path string) string {
	b, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	var receipt vcReceipt
	if json.Unmarshal(b, &receipt) != nil {
		return ""
	}
	return receipt.Toplevel
}

func vcReceiptName(name string) bool {
	if len(name) != 64 {
		return false
	}
	for _, c := range name {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

func vcGCReceipts(toplevel, keepKey string) {
	entries, err := os.ReadDir(vcReceiptDir)
	if err != nil {
		return
	}
	for _, entry := range entries {
		if !vcReceiptName(entry.Name()) || entry.IsDir() {
			continue
		}
		path := filepath.Join(vcReceiptDir, entry.Name())
		info, err := entry.Info()
		if err != nil {
			continue
		}
		if time.Since(info.ModTime()) > 7*24*time.Hour || (entry.Name() != keepKey && vcReadReceiptToplevel(path) == toplevel) {
			_ = os.Remove(path)
		}
	}
}

func vcStaleReceiptFor(toplevel string) bool {
	entries, err := os.ReadDir(vcReceiptDir)
	if err != nil {
		return false
	}
	for _, entry := range entries {
		if vcReceiptName(entry.Name()) && !entry.IsDir() && vcReadReceiptToplevel(filepath.Join(vcReceiptDir, entry.Name())) == toplevel {
			return true
		}
	}
	return false
}
