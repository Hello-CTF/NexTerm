package applog

import (
	"encoding/json"
	"log/slog"
	"strings"
	"testing"

	"github.com/Hello-CTF/NexTerm/internal/secretmask"
)

func TestRedactText(t *testing.T) {
	privateKey := "-----BEGIN OPENSSH PRIVATE KEY-----\nabc\n-----END OPENSSH PRIVATE KEY-----"
	for _, test := range []struct {
		input  string
		secret string
	}{
		{"password=hunter2 x=1", "hunter2"},
		{"api_key: sk-123456", "sk-123456"},
		{"mysql -uroot -pSup3rSecret db", "Sup3rSecret"},
		{"redis -a Sup3rSecret", "Sup3rSecret"},
		{"Authorization: Bearer abc.def.ghi", "abc.def.ghi"},
		{privateKey, "abc"},
		{"redis://admin:Secret1@host:6379/0", "Secret1"},
		{`{"password":"json-value","role":"admin"}`, "json-value"},
		{`{"password":"prefix\"suffix-value","role":"admin"}`, "suffix-value"},
		{"password='two words' role=admin", "two words"},
	} {
		if got := RedactText(test.input); strings.Contains(got, test.secret) || !strings.Contains(got, "***") {
			t.Errorf("RedactText(%q)=%q", test.input, got)
		}
	}
	if got := RedactText("docker ps -a"); got != "docker ps -a" {
		t.Fatalf("normal text changed: %q", got)
	}
	redacted := RedactText(`{"password":"prefix\"suffix-value","role":"admin"}`)
	var payload map[string]string
	if err := json.Unmarshal([]byte(redacted), &payload); err != nil || payload["password"] != "***" || payload["role"] != "admin" {
		t.Fatalf("redacted JSON is invalid or changed unrelated fields: %q, %v", redacted, err)
	}
}

// A token that nothing names still has to go, in a message and in a value.
func TestRedactingHandlerMasksBareTokens(t *testing.T) {
	token := "gh" + "p_" + strings.Repeat("FAKEfake0123", 3)
	var out strings.Builder
	slog.New(NewRedactingHandler(slog.NewTextHandler(&out, nil))).Info("push with "+token+" failed", "output", "remote: "+token)
	if got := out.String(); strings.Contains(got, token) || strings.Count(got, "***") != 2 {
		t.Fatalf("log line = %q", got)
	}
}

func redactAllRules(input string) string {
	input = secretmask.Text(input, "***")
	for _, rule := range redactions {
		input = rule.pattern.ReplaceAllString(input, rule.replacement)
	}
	return input
}

func TestRedactTextMatchesUnfilteredRulesOnEveryRuleAndBoundary(t *testing.T) {
	inputs := []string{
		"",
		"plain log line without secrets",
		"docker ps -a",
		"b",
		"B",
		"bear",
		"BEARE",
		"bearer",
		"Bearer",
		"unbearerable",
		"bearer abc123",
		"prefix BEARER tok.en+~/_ suffix",
		"bearer\ttoken123",
		"bearer\nTOKEN456",
		"bearer   abc/def==",
		"中文日志：连接正常，耗时 12ms",
		"invalid utf8 \xff\xfe without triggers",
		"invalid utf8 bearer \xffabc",
		"https://user:p%40ss@example.com/path",
		"postgres://admin:s3cr3t@db.local:5432/app?sslmode=disable",
		`{"password":"json-value","role":"admin"}`,
		`{"API_KEY" : "sk-live-123"}`,
		`{"access-key":"\t"}`,
		`{"token":""}`,
		`{"pwd":"prefix\"suffix"}`,
		"password='two words' role=admin",
		`SECRET = "quoted secret"`,
		"pwd=''",
		"api-key : 'x y'",
		"password=hunter2 x=1",
		"token: abc123",
		"access_key=xyz",
		"passwd:foo",
		"ſecret=UnicodeLongSSecret",
		"apiKey=UnicodeKelvinSecret",
		"-pSup3rSecret",
		"-PSup3rSecret",
		"mysql -uroot -pSup3rSecret db",
		"\t-pSecret\n",
		"--password=Secret",
		"--PASSWORD Secret",
		"cmd --password Secret",
		"redis -a Sup3rSecret",
		"redis -A Sup3rSecret",
		"cli -a\tSup3rSecret",
		"Authorization: Bearer abc.def.ghi",
		"authorization : Basic dXNlcjpwYXNz",
		"AUTHORIZATION:xyz\nnext-line-visible",
		"-----BEGIN OPENSSH PRIVATE KEY-----\nabc\ndef\n-----END OPENSSH PRIVATE KEY-----",
		"-----BEGIN RSA PRIVATE KEY-----\r\nabc\r\n-----END RSA PRIVATE KEY-----",
		"-----BEGIN PRIVATE KEY-----\n-----END PRIVATE KEY-----",
	}
	for _, input := range inputs {
		want := redactAllRules(input)
		got := RedactText(input)
		if got != want {
			t.Errorf("RedactText(%q) = %q, want unfiltered result %q", input, got, want)
		}
		if want != input && !mayNeedRedaction(input) {
			t.Errorf("mayNeedRedaction(%q) = false, but redaction changed it to %q", input, want)
		}
	}

	// Cross punctuation and keyword fragments with prefixes/suffixes to guard against
	// any rule gaining a match path that the prefilter could miss.
	fragments := []string{
		"", "a", "B", "BEARER", "bearer", "ſ", "K", "secret", "password", "pwd", "token", "api_key", "accesskey", "authorization",
		":", "=", "@", "-", "--", "\"", "'", " ", "\t", "\n", "://", "-p", "-P", "-a", "-A", "--password=", "PRIVATE KEY",
	}
	for _, prefix := range fragments {
		for _, core := range fragments {
			for _, suffix := range fragments {
				input := prefix + core + suffix
				if got, want := RedactText(input), redactAllRules(input); got != want {
					t.Fatalf("RedactText(%q) = %q, want %q", input, got, want)
				}
			}
		}
	}
}
