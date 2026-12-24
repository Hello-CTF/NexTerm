package secretmask

import (
	"strings"
	"testing"
)

const mask = "<masked>"

// fake makes the body of a token at run time. No finished token stands in this file, or scanners would report it.
func fake(n int) string { return strings.Repeat("FAKEfake0123", n/12+1)[:n] }

func fakeKey(kind string) (begin, body, end string) {
	return "-----BEGIN " + kind + "PRIVATE" + " KEY-----", fake(64) + "\n" + fake(64) + "\n" + fake(30) + "==", "-----END " + kind + "PRIVATE" + " KEY-----"
}

func credentials() map[string]string {
	begin, body, end := fakeKey("RSA ")
	return map[string]string{
		"github":              "gh" + "p_" + fake(36),
		"github app":          "gh" + "s_" + fake(36),
		"github fine-grained": "github" + "_pat_" + fake(22) + "_" + fake(59),
		"gitlab":              "gl" + "pat-" + fake(20),
		"gitlab routable":     "gl" + "pat-" + fake(40) + ".01." + "0a1b2c3d4",
		"gitlab runner":       "GR" + "1348941" + fake(20),
		"aws":                 "AK" + "IA" + "FAKEFAKEFAKE2345",
		"aws bedrock":         "AB" + "SK" + fake(110) + "=",
		"slack bot":           "xo" + "xb-" + "1234567890-1234567890123-" + fake(24),
		"slack app":           "xa" + "pp-1-A0FAKE-1234567890-" + strings.ToLower(fake(40)),
		"google":              "AI" + "za" + fake(35),
		"npm":                 "np" + "m_" + fake(36),
		"hugging face":        "h" + "f_" + strings.Repeat("FAKEfake", 5)[:34],
		"openai":              "s" + "k-proj-" + fake(74) + "T3Blbk" + "FJ" + fake(74),
		"anthropic":           "s" + "k-ant-api03-" + fake(93) + "AA",
		"lower case":          "s" + "k-" + strings.Repeat("0123fakefake", 3)[:32],
		"jwt":                 "ey" + "JhbGciOiJIUzI1NiJ9." + "ey" + "JzdWIiOiJmYWtlIn0." + fake(43),
		"private key":         begin + "\n" + body + "\n" + end,
		"private key as JSON": strings.ReplaceAll(begin+"\n"+body+"\n"+end, "\n", `\n`),
	}
}

func TestTextMasksCredentials(t *testing.T) {
	for name, secret := range credentials() {
		for _, frame := range [][2]string{{"", ""}, {"using ", " for it"}, {`{"k":"`, `","n":1}`}, {"a\n", "\nb"}, {`a\n`, `\nb`}, {"x='", "';"}, {"(", "),"}, {"日志：", "。"}} {
			if got, want := Text(frame[0]+secret+frame[1], mask), frame[0]+mask+frame[1]; got != want {
				t.Errorf("%s between %q and %q: got %q", name, frame[0], frame[1], got)
			}
		}
		if got := Text(secret+" "+secret, mask); got != mask+" "+mask {
			t.Errorf("%s twice: got %q", name, got)
		}
		if got := Text(Text(secret, mask), mask); got != mask {
			t.Errorf("%s masked twice: got %q", name, got)
		}
	}
	for text, want := range map[string]string{
		"postgres://app:fake-pw@db:5432/app":                              "postgres://app:" + mask + "@db:5432/app",
		"redis://:fake-pw@cache":                                          "redis://:" + mask + "@cache",
		"a://u:one@h b://u:two@h":                                         "a://u:" + mask + "@h b://u:" + mask + "@h",
		"https://hooks.slack" + ".com/services/T0FAKE/B0FAKE/" + fake(24): "https://hooks.slack.com/services/" + mask,
	} {
		if got := Text(text, mask); got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	}
}

// An output limit cuts anywhere. What is left of a token must not show, unless too little is left to tell.
func TestTextMasksCutTokens(t *testing.T) {
	for name, secret := range credentials() {
		if name == "aws" || name == "aws bedrock" || strings.HasPrefix(name, "private key") {
			continue // AWS access key IDs have one length; keys have their own test
		}
		cut := secret[:len(secret)*9/10]
		if got := Text("log: "+cut, mask); got != "log: "+mask {
			t.Errorf("%s cut to %d of %d bytes: got %q", name, len(cut), len(secret), got)
		}
	}
}

func TestTextPrivateKeyWithoutEnd(t *testing.T) {
	begin, body, end := fakeKey("")
	for text, want := range map[string]string{
		"a\n" + begin + "\n" + body[:100]:                                                          "a\n" + mask,
		begin + "\n" + body + "\n\nThe next paragraph stays.":                                      mask + "\n\nThe next paragraph stays.",
		begin + "\nProc-Type: 4,ENCRYPTED\nDEK-Info: AES-128-CBC,00\n\n" + body + "\n$ ls":         mask + "\n$ ls",
		"a.pem:1:" + begin + "\nb.pem:1:" + begin + "\nok":                                         "a.pem:1:" + begin + "\nb.pem:1:" + begin + "\nok",
		"a.pem:1:" + begin + "\nb.pem:1:" + begin + "\n" + body + "\n" + end + "\nok":              "a.pem:1:" + begin + "\nb.pem:1:" + mask + "\nok",
		"-----BEGIN PUBLIC KEY-----\n" + body + "\n-----END PUBLIC KEY-----":                       "-----BEGIN PUBLIC KEY-----\n" + body + "\n-----END PUBLIC KEY-----",
		"-----BEGIN CERTIFICATE-----\n" + body + "\n-----END CERTIFICATE-----\n" + begin + "\nnot": "-----BEGIN CERTIFICATE-----\n" + body + "\n-----END CERTIFICATE-----\n" + begin + "\nnot",
	} {
		if got := Text(text, mask); got != want {
			t.Errorf("Text(%q)\n got %q\nwant %q", text, got, want)
		}
	}
}

func TestTextLeavesOrdinaryOutputReadable(t *testing.T) {
	for _, text := range []string{
		"commit 66a1e48a1f0b3c5d7e9f1a2b3c4d5e6f708192a3",
		"550e8400-e29b-41d4-a716-446655440000 01J9ZK3V7M8Q2W4X6Y8Z0A1B2C 01AKIA7M8Q2W4X6Y8Z0A1B2C3D",
		"docker://sha256:9f86d081884c7d659a2feaa0c55ad015a3bf4f1b2b0b822cd15d6c15b0f00a08",
		"nginx@sha256:9f86d081884c7d659a2feaa0c55ad015a3bf4f1b2b0b822cd15d6c15b0f00a08",
		"SHA256:47DEQpj8HBSa+/TImW+5JCeuQeRkm5NMpJWZG3hSuFU",
		"iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNk+M9QDwADhgGAWjR9awAAAABJRU5ErkJggg==",
		`{"proxy":"http://proxy:3128","mail":"ann@example.com"}`,
		"continue: eyJ2IjoibWV0YS5rOHMuaW8vdjEiLCJydiI6MTIzNDU2fQ",
		"/var/lib/docker/overlay2/9f86d081884c7d659a2feaa0c55ad015/merged/usr/share/doc",
		`C:\Users\ann\AppData\Local\Programs\nexterm`,
		"npm_config_user_agent=npm/11 npm_package_dependencies_typescript npm_lifecycle_event",
		"hf_hub_download_timeout_seconds hf_transfer_enabled_by_default_everywhere",
		"sk-learn-model-server-deployment-7f9c6d5b4-x2x9z task-9f86d081884c7d659a2feaa0c55ad015 disk-9f86d081884c7d659a2feaa0c55ad015",
		"glft-short glrt-1 xoxb- xoxb-test AKIA ASIAN AKIAlowercase0000 github_pat_ ghp_short",
		"http://localhost:8080/a@b https://example.com:443/x?y=z ssh://git@example.com:22/repo.git http://[::1]:80/ a@b",
		"url: http://proxy:3128, mail: ann@example.com",
		"-----BEGIN OPENSSH PRIVATE KEY----- marks the start of a key file",
		"eyJhbGciOi.txt eyJ.a.b",
		"invalid \xff\xfe bytes, 中文日志：连接正常",
	} {
		if got := Text(text, mask); got != text {
			t.Errorf("Text(%q) = %q", text, got)
		}
	}
}

// Every pattern must start with one of its prefixes, or the search for prefixes would skip it.
func TestPrefixesCoverPatterns(t *testing.T) {
	for name, secret := range credentials() {
		if seen(secret) == 0 {
			t.Errorf("%s has no known prefix", name)
		}
	}
	for _, rule := range rules {
		if got := rule.pattern.NumSubexp(); got != 2 {
			t.Errorf("%s has %d groups, want 2", rule.pattern, got)
		}
	}
}

func BenchmarkTextWithoutCredentials(b *testing.B) {
	text := strings.Repeat("2026-12-24 07:00:00 GET /api/items/7f3c9a?page=2 200 12ms from worker-3; ", 60)
	b.SetBytes(int64(len(text)))
	for b.Loop() {
		Text(text, mask)
	}
}
