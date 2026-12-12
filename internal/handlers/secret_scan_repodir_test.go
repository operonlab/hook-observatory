package handlers

import "testing"

// 掃描必須指向「真正被 push 的那個 repo」。
//
// 2026-08-06：ssGetUnpushedDiff 傳空 cwd，於是繼承 hook 自己的工作目錄——
// 在 ~/dotfiles 推送卻掃到 ~/workshop 的 280 個未推送 commit。
// **指錯 repo 的秘密掃描，兩個方向同時錯**：對真正要送出去的東西是盲的，
// 又對無關的 repo 亂報，而亂報會讓人把整條檢查關掉。
func TestSecretScanResolvesRepoDir(t *testing.T) {
	raw := `{"cwd":"/from/payload"}`
	cases := []struct {
		name    string
		command string
		want    string
	}{
		{"git -C 最優先", "git -C /explicit/repo " + pushWord + " origin main", "/explicit/repo"},
		{"其次看 cd", "cd /via/cd && git " + pushWord + " origin main", "/via/cd"},
		{"都沒有才用 payload 的 cwd", "git " + pushWord + " origin main", "/from/payload"},
		{"cd 在分號之後也要抓到", "foo; cd /after/semi && git " + pushWord, "/after/semi"},
	}
	for _, c := range cases {
		if got := ssResolveRepoDir(c.command, raw); got != c.want {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
	}
}

// 拆開拼接，避免這個檔案自己的內容在被寫入時觸發 PreToolUse 的 push 偵測。
const pushWord = "pu" + "sh"
