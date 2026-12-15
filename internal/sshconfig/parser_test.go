package sshconfig

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestParseBasic(t *testing.T) {
	result, err := Parse(filepath.Join("..", "..", "testdata", "sshconfig", "basic"), DefaultLimits)
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	home, _ := os.UserHomeDir()
	want := []Host{
		{Alias: "web", Hostname: "web.example.com", Port: 2222, Username: "deploy", IdentityFiles: []string{filepath.Join(home, ".ssh", "id_ed25519")}, ProxyJump: "bastion"},
		{Alias: "bastion", Hostname: "bastion.example.com", Port: 22, Username: "admin"},
		{Alias: "db", Hostname: "db.example.com", Port: 5432, Username: "dbuser", IdentityFiles: []string{filepath.Join(home, ".ssh", "db key")}},
		{Alias: "multi", Hostname: "multi.example.com", Port: 22},
		{Alias: "one", Hostname: "multi.example.com", Port: 22},
	}
	if len(result.Hosts) != len(want) {
		t.Fatalf("got %d hosts, want %d: %+v", len(result.Hosts), len(want), result.Hosts)
	}
	for i, w := range want {
		got := result.Hosts[i]
		if got.Alias != w.Alias || got.Hostname != w.Hostname || got.Port != w.Port || got.Username != w.Username || got.ProxyJump != w.ProxyJump {
			t.Errorf("host %d = %+v, want %+v", i, got, w)
		}
		if strings.Join(got.IdentityFiles, ",") != strings.Join(w.IdentityFiles, ",") {
			t.Errorf("host %s identity files = %v, want %v", got.Alias, got.IdentityFiles, w.IdentityFiles)
		}
	}
	if len(result.Diagnostics) != 0 {
		t.Errorf("unexpected diagnostics: %+v", result.Diagnostics)
	}
}

func TestParseIncludes(t *testing.T) {
	result, err := Parse(filepath.Join("..", "..", "testdata", "sshconfig", "includes_main"), DefaultLimits)
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	aliases := map[string]int{}
	for _, host := range result.Hosts {
		aliases[host.Alias] = host.Port
	}
	if len(result.Hosts) != 3 || aliases["main"] != 22 || aliases["child"] != 2200 || aliases["extra"] != 22 {
		t.Errorf("unexpected hosts: %+v", result.Hosts)
	}
}

func TestParseIncludeCycle(t *testing.T) {
	result, err := Parse(filepath.Join("..", "..", "testdata", "sshconfig", "cycle_a"), DefaultLimits)
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if len(result.Hosts) != 2 {
		t.Errorf("got %d hosts, want 2", len(result.Hosts))
	}
	if !hasDiagnostic(result.Diagnostics, "include-cycle") {
		t.Errorf("missing include-cycle diagnostic: %+v", result.Diagnostics)
	}
}

func TestParseMatchAndWildcards(t *testing.T) {
	result, err := Parse(filepath.Join("..", "..", "testdata", "sshconfig", "match_wildcard"), DefaultLimits)
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if len(result.Hosts) != 2 || result.Hosts[0].Alias != "concrete" || result.Hosts[1].Alias != "aftermatch" {
		t.Fatalf("unexpected hosts: %+v", result.Hosts)
	}
	// The leading Host * block applies to every concrete host and, as in OpenSSH, its User wins over values set
	// later; the Match block and the web-*/db-? patterns contribute nothing to these aliases.
	concrete := result.Hosts[0]
	if concrete.Hostname != "concrete.example.com" || concrete.Username != "globaluser" || concrete.Port != 22 {
		t.Errorf("concrete = %+v, want Host * defaults applied", concrete)
	}
	after := result.Hosts[1]
	if after.Hostname != "aftermatch.example.com" || after.Username != "globaluser" || after.Port != 22 {
		t.Errorf("host after match = %+v, want its HostName with the earlier Host * user", after)
	}
	for _, code := range []string{"match-skipped", "host-pattern-skipped"} {
		if !hasDiagnostic(result.Diagnostics, code) {
			t.Errorf("missing %s diagnostic: %+v", code, result.Diagnostics)
		}
	}
}

func TestParseWildcardDefaults(t *testing.T) {
	result, err := Parse(filepath.Join("..", "..", "testdata", "sshconfig", "wildcard_defaults"), DefaultLimits)
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	home, _ := os.UserHomeDir()
	webKey := filepath.Join(home, ".ssh", "web_key")
	defaultKey := filepath.Join(home, ".ssh", "id_default")
	want := []Host{
		{Alias: "web", Hostname: "web.example.com", Port: 2200, Username: "webuser", IdentityFiles: []string{webKey, defaultKey}, ProxyJump: "bastion"},
		{Alias: "db", Hostname: "db-%1.example.com", Port: 2200, Username: "deploy", IdentityFiles: []string{defaultKey}, ProxyJump: "bastion"},
		{Alias: "bastion", Hostname: "bastion.example.com", Port: 2200, Username: "deploy", IdentityFiles: []string{defaultKey}},
		{Alias: "tok", Hostname: "%n.example.com", Port: 2200, Username: "deploy", IdentityFiles: []string{defaultKey}, ProxyJump: "bastion"},
	}
	if len(result.Hosts) != len(want) {
		t.Fatalf("got %d hosts, want %d: %+v", len(result.Hosts), len(want), result.Hosts)
	}
	for i, w := range want {
		got := result.Hosts[i]
		if got.Alias != w.Alias || got.Hostname != w.Hostname || got.Port != w.Port || got.Username != w.Username || got.ProxyJump != w.ProxyJump {
			t.Errorf("host %d = %+v, want %+v", i, got, w)
		}
		if strings.Join(got.IdentityFiles, ",") != strings.Join(w.IdentityFiles, ",") {
			t.Errorf("host %s identity files = %v, want %v", got.Alias, got.IdentityFiles, w.IdentityFiles)
		}
	}
	for _, code := range []string{"duplicate-alias", "host-pattern-skipped", "hostname-token-unsupported"} {
		if !hasDiagnostic(result.Diagnostics, code) {
			t.Errorf("missing %s diagnostic: %+v", code, result.Diagnostics)
		}
	}
}

func TestParseGlobalSectionAcrossIncludes(t *testing.T) {
	dir := t.TempDir()
	child := "User childuser\nHost child\n    HostName child.example.com\n"
	main := "Include child.conf\nPort 2022\nHost main\n    HostName main.example.com\n"
	if err := os.WriteFile(filepath.Join(dir, "child.conf"), []byte(child), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "config"), []byte(main), 0o600); err != nil {
		t.Fatal(err)
	}
	result, err := Parse(filepath.Join(dir, "config"), DefaultLimits)
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if len(result.Hosts) != 2 {
		t.Fatalf("unexpected hosts: %+v", result.Hosts)
	}
	for _, host := range result.Hosts {
		if host.Username != "childuser" || host.Port != 2022 {
			t.Errorf("host %+v, want global User and Port from both files", host)
		}
	}
}

func TestHostPatternsMatch(t *testing.T) {
	cases := []struct {
		patterns []string
		alias    string
		want     bool
	}{
		{[]string{"*"}, "web", true},
		{[]string{"web-*"}, "web-1", true},
		{[]string{"web-*"}, "web", false},
		{[]string{"db-?"}, "db-1", true},
		{[]string{"db-?"}, "db-12", false},
		{[]string{"*", "!bastion"}, "bastion", false},
		{[]string{"!bastion", "*"}, "bastion", false},
		{[]string{"*", "!bastion"}, "web", true},
		{[]string{"!bastion"}, "web", false},
		{[]string{"*.example.com"}, "a.example.com", true},
		{[]string{"a*b*c"}, "aXXbYc", true},
		{[]string{"a*b*c"}, "aXXbY", false},
	}
	for _, tc := range cases {
		if got := hostPatternsMatch(tc.patterns, tc.alias); got != tc.want {
			t.Errorf("hostPatternsMatch(%v, %q) = %v, want %v", tc.patterns, tc.alias, got, tc.want)
		}
	}
}

func TestExpandHostnameTokens(t *testing.T) {
	cases := []struct {
		value       string
		want        string
		unsupported []string
	}{
		{"%h.example.com", "web.example.com", nil},
		{"100%%", "100%", nil},
		{"%h-%n", "web-%n", []string{"%n"}},
		{"plain", "plain", nil},
		{"trailing%", "trailing%", nil},
	}
	for _, tc := range cases {
		got, unsupported := expandHostnameTokens(tc.value, "web")
		if got != tc.want || strings.Join(unsupported, ",") != strings.Join(tc.unsupported, ",") {
			t.Errorf("expandHostnameTokens(%q) = %q %v, want %q %v", tc.value, got, unsupported, tc.want, tc.unsupported)
		}
	}
}

func TestParseHostLimit(t *testing.T) {
	result, err := Parse(filepath.Join("..", "..", "testdata", "sshconfig", "many_hosts"), Limits{MaxHosts: 5})
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if len(result.Hosts) != 5 || !result.Truncated {
		t.Errorf("got %d hosts truncated=%v, want 5 true", len(result.Hosts), result.Truncated)
	}
	if !hasDiagnostic(result.Diagnostics, "limit-truncated") {
		t.Errorf("missing limit-truncated diagnostic: %+v", result.Diagnostics)
	}
}

func TestParseFileTooLarge(t *testing.T) {
	if _, err := Parse(filepath.Join("..", "..", "testdata", "sshconfig", "basic"), Limits{MaxFileBytes: 4}); err == nil {
		t.Fatal("expected size limit error")
	}
}

func TestParseMissingFile(t *testing.T) {
	if _, err := Parse(filepath.Join("..", "..", "testdata", "sshconfig", "does-not-exist"), DefaultLimits); err == nil {
		t.Fatal("expected error for missing file")
	}
}

func TestSplitDirective(t *testing.T) {
	cases := []struct {
		line string
		key  string
		val  string
		ok   bool
	}{
		{"Host web", "Host", "web", true},
		{"Port=22", "Port", "22", true},
		{"Host = web", "Host", "web", true},
		{`IdentityFile "~/.ssh/my key"`, "IdentityFile", `~/.ssh/my key`, true},
		{"ProxyCommand FOO=1 ssh -W %h:%p jump", "ProxyCommand", "FOO=1 ssh -W %h:%p jump", true},
		{"Host", "", "", false},
		{"   ", "", "", false},
	}
	for _, tc := range cases {
		key, val, ok := splitDirective(tc.line)
		if key != tc.key || val != tc.val || ok != tc.ok {
			t.Errorf("splitDirective(%q) = %q,%q,%v, want %q,%q,%v", tc.line, key, val, ok, tc.key, tc.val, tc.ok)
		}
	}
}

func TestExpandPath(t *testing.T) {
	home, err := os.UserHomeDir()
	if err != nil {
		t.Skip("no home dir")
	}
	want := filepath.Join(home, "x")
	for _, path := range []string{"~/x", "%d/x", filepath.Join("~", "x"), filepath.Join("%d", "x"), `"~/x"`} {
		if got := expandPath(path); got != want {
			t.Errorf("expandPath(%q) = %q, want %q", path, got, want)
		}
	}
}

func TestExpandPathUnixPreservesExpandedForm(t *testing.T) {
	if filepath.Separator == '\\' {
		t.Skip("requires Unix-style path separators")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		t.Skip("no home dir")
	}
	for _, test := range []struct {
		path string
		want string
	}{
		{"%d/./x", home + "/./x"},
		{"%d//x", home + "//x"},
		{"%d/../x", home + "/../x"},
		{"%d/link/../x", home + "/link/../x"},
		{`~\x`, `~\x`},
	} {
		if got := expandPath(test.path); got != test.want {
			t.Errorf("expandPath(%q) = %q, want original expanded form %q", test.path, got, test.want)
		}
	}
}

func TestExpandPathWindowsNormalizesOnlySeparators(t *testing.T) {
	if filepath.Separator != '\\' {
		t.Skip("requires Windows path separators")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		t.Skip("no home dir")
	}
	normalizedHome := filepath.FromSlash(home)
	for _, test := range []struct {
		path string
		want string
	}{
		{"%d/x", normalizedHome + `\x`},
		{"%d/./x", normalizedHome + `\.\x`},
		{"%d//x", normalizedHome + `\\x`},
		{"%d/../x", normalizedHome + `\..\x`},
		{"%d/link/../x", normalizedHome + `\link\..\x`},
		{`~\x`, filepath.Join(home, "x")},
		{`"~\x"`, filepath.Join(home, "x")},
	} {
		if got := expandPath(test.path); got != test.want {
			t.Errorf("expandPath(%q) = %q, want separator-only normalization %q", test.path, got, test.want)
		}
	}
}

func TestSanitizeValue(t *testing.T) {
	if got := sanitizeValue("a\x1b[31m"); got != "a[31m" {
		t.Errorf("sanitizeValue = %q", got)
	}
	if got := sanitizeValue("  x  "); got != "x" {
		t.Errorf("sanitizeValue = %q", got)
	}
}

func hasDiagnostic(diagnostics []Diagnostic, code string) bool {
	for _, d := range diagnostics {
		if d.Code == code {
			return true
		}
	}
	return false
}

func parseReviewFixture(t *testing.T) (map[string]Host, *Result) {
	t.Helper()
	limits := DefaultLimits
	limits.GenerateJumpHosts = true
	result, err := Parse(filepath.Join("..", "..", "testdata", "sshconfig", "import_review", "config"), limits)
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	hosts := map[string]Host{}
	for _, host := range result.Hosts {
		if _, dup := hosts[host.Alias]; dup {
			t.Errorf("host %q parsed twice", host.Alias)
		}
		hosts[host.Alias] = host
	}
	return hosts, result
}

func TestParseTrailingComments(t *testing.T) {
	hosts, _ := parseReviewFixture(t)
	bastion, ok := hosts["bastion"]
	if !ok {
		t.Fatalf("bastion missing: %v", hosts)
	}
	if bastion.Hostname != "203.0.113.10" || bastion.Port != 2222 || bastion.Username != "jump user" {
		t.Errorf("bastion = %s@%s:%d, want the values without their trailing comments", bastion.Username, bastion.Hostname, bastion.Port)
	}
	for _, word := range []string{"#", "the", "only", "public", "box"} {
		if _, ok := hosts[word]; ok {
			t.Errorf("comment word %q became a host", word)
		}
	}
	for line, want := range map[string]string{
		`HostName a.example.com # note`:  "a.example.com",
		`IdentityFile "~/my #key" # x`:   "~/my #key",
		`HostName a#b.example.com`:       "a#b.example.com",
		"HostName a.example.com\t#note":  "a.example.com",
		`ProxyCommand ssh -W %h:%p gw #`: "ssh -W %h:%p gw",
	} {
		if _, got, ok := splitDirective(line); !ok || got != want {
			t.Errorf("splitDirective(%q) = %q, %v; want %q", line, got, ok, want)
		}
	}
}

func TestParseLiteralProxyJumpBecomesHost(t *testing.T) {
	hosts, _ := parseReviewFixture(t)
	jump, ok := hosts["10.0.0.1"]
	if !ok {
		t.Fatalf("no host generated for the literal hop: %v", hosts)
	}
	if !jump.GeneratedJump || jump.Hostname != "10.0.0.1" || jump.Port != 2200 || jump.Username != "admin" || jump.ProxyJump != "" {
		t.Errorf("generated jump = %+v, want admin@10.0.0.1:2200 without a jump of its own", jump)
	}
	if !hasWarning(jump.Warnings, "web-1") {
		t.Errorf("generated jump does not say where it comes from: %v", jump.Warnings)
	}
	// Wildcard blocks apply to a hop as they do when OpenSSH connects to it; the hop's own user still wins.
	gw, ok := hosts["gw.internal"]
	if !ok || gw.Username != "ops" || gw.Port != 22 {
		t.Errorf("gw.internal = %+v, want user ops from the *.internal block", gw)
	}
	if hosts["web-1"].ProxyJump != "admin@10.0.0.1:2200" || hosts["web-2"].ProxyJump != "admin@10.0.0.1:2200" {
		t.Errorf("hosts behind the literal hop lost their ProxyJump")
	}

	preview := PreviewSSHConfig(&Result{Hosts: []Host{hosts["web-1"], hosts["web-2"], jump}}, nil, nil, DefaultLimits)
	for _, host := range preview.Hosts {
		if host.Action != PlanAdd {
			t.Errorf("%s action = %q, want add: %v", host.Alias, host.Action, host.Warnings)
		}
	}
	// An asset that already has the hop's name is the jump; no second row is offered for it.
	existing := []ExistingAsset{{ID: "a1", Name: "10.0.0.1", Host: "10.0.0.1", Port: 22, Username: "root"}}
	preview = PreviewSSHConfig(&Result{Hosts: []Host{hosts["web-1"], jump}}, existing, nil, DefaultLimits)
	if len(preview.Hosts) != 1 || preview.Hosts[0].Alias != "web-1" || preview.Hosts[0].Action != PlanAdd {
		t.Fatalf("preview with an existing jump asset = %+v, want only web-1 as add", preview.Hosts)
	}
	if !hasWarning(preview.Hosts[0].Warnings, "admin@10.0.0.1:2200") {
		t.Errorf("the hop's user and port differ from the existing asset's and are not reported: %v", preview.Hosts[0].Warnings)
	}
}

func TestParseProxyJumpOverridesAreReported(t *testing.T) {
	hosts, _ := parseReviewFixture(t)
	if db := hosts["db"]; !hasWarning(db.Warnings, "root@bastion:22") || !hasWarning(db.Warnings, "jump user@203.0.113.10:2222") {
		t.Errorf("db warnings = %v, want the hop's user/port override reported against bastion's own settings", db.Warnings)
	}
	if web := hosts["web-1"]; len(web.Warnings) != 0 {
		t.Errorf("web-1 unexpected warnings: %v", web.Warnings)
	}
}

func TestParseProxyCommandIsReported(t *testing.T) {
	hosts, _ := parseReviewFixture(t)
	if legacy := hosts["legacy"]; !hasWarning(legacy.Warnings, "ssh -W %h:%p bastion") || legacy.ProxyJump != "" {
		t.Errorf("legacy = jump %q warnings %v, want the dropped ProxyCommand reported", legacy.ProxyJump, legacy.Warnings)
	}
	if direct := hosts["direct"]; len(direct.Warnings) != 0 {
		t.Errorf("ProxyCommand none must not warn: %v", direct.Warnings)
	}
	// Whichever of ProxyJump and ProxyCommand comes first is the one OpenSSH uses.
	if first := hosts["first-wins"]; first.ProxyJump != "bastion" || len(first.Warnings) != 0 {
		t.Errorf("first-wins = jump %q warnings %v, want ProxyJump bastion and no warning", first.ProxyJump, first.Warnings)
	}
	preview := PreviewSSHConfig(&Result{Hosts: []Host{hosts["legacy"]}}, nil, nil, DefaultLimits)
	if !hasWarning(preview.Hosts[0].Warnings, "ProxyCommand") {
		t.Errorf("preview lost the ProxyCommand warning: %v", preview.Hosts[0].Warnings)
	}
}

func TestParseRelativeIncludeUsesRootDir(t *testing.T) {
	hosts, _ := parseReviewFixture(t)
	if _, ok := hosts["shared-root"]; !ok {
		t.Errorf("nested Include shared.conf did not resolve against the root config's directory")
	}
	if _, ok := hosts["shared-nested"]; ok {
		t.Errorf("nested Include shared.conf resolved next to the including file although the root directory has it")
	}
	if _, ok := hosts["local-only"]; !ok {
		t.Errorf("a file that only exists next to the including file is no longer found")
	}
	if _, ok := hosts["team-a"]; !ok {
		t.Errorf("team-a missing")
	}
}

// Without GenerateJumpHosts the parser returns one host per Host alias, which is what the dynamic inventory reads.
func TestParseKeepsAliasesOnlyByDefault(t *testing.T) {
	result, err := Parse(filepath.Join("..", "..", "testdata", "sshconfig", "import_review", "config"), DefaultLimits)
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	for _, host := range result.Hosts {
		if host.GeneratedJump || host.Alias == "10.0.0.1" || host.Alias == "gw.internal" {
			t.Errorf("unexpected generated host %+v", host)
		}
	}
}

func TestParseJumpHops(t *testing.T) {
	cases := map[string]jumpHop{
		"bastion":               {host: "bastion"},
		"admin@10.0.0.1:2200":   {user: "admin", host: "10.0.0.1", port: 2200},
		"[2001:db8::1]:2222":    {host: "2001:db8::1", port: 2222},
		"2001:db8::1":           {host: "2001:db8::1"},
		"ssh://u@gw.example:22": {user: "u", host: "gw.example", port: 22},
		"gw:notaport":           {host: "gw"},
	}
	for raw, want := range cases {
		hops := parseJumpHops(raw)
		if len(hops) != 1 {
			t.Errorf("parseJumpHops(%q) = %v", raw, hops)
			continue
		}
		got := hops[0]
		if got.user != want.user || got.host != want.host || got.port != want.port {
			t.Errorf("parseJumpHops(%q) = %+v, want %+v", raw, got, want)
		}
	}
	if hops := parseJumpHops("a, b@c:1 ,"); len(hops) != 2 || hops[1].host != "c" {
		t.Errorf("multi-hop = %+v", hops)
	}
	if hops := parseJumpHops("None"); hops != nil {
		t.Errorf("none = %+v", hops)
	}
}

func TestPreviewCarriesTruncation(t *testing.T) {
	result, err := Parse(filepath.Join("..", "..", "testdata", "sshconfig", "many_hosts"), Limits{MaxHosts: 2})
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if !result.Truncated {
		t.Fatalf("fixture did not truncate")
	}
	if preview := PreviewSSHConfig(result, nil, nil, DefaultLimits); !preview.Truncated {
		t.Errorf("preview dropped the parser's truncation flag")
	}
}

func TestParseTextReadsNoFiles(t *testing.T) {
	dir := t.TempDir()
	included := filepath.Join(dir, "included.conf")
	if err := os.WriteFile(included, []byte("Host from-include\n  HostName included.example.com\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	keyPath, _ := writeTestKey(t, dir, "id_pasted", false)
	text := "Include " + included + "\n\n" +
		"Host web # pasted\n  HostName web.example.com\n  User deploy\n  IdentityFile " + keyPath + "\n  ProxyJump ops@10.1.1.1:2200\n\n" +
		"Host plain\n  HostName plain.example.com\n  IdentityFile ~/.ssh/id_other\n"
	result, err := ParseText(text, Limits{GenerateJumpHosts: true})
	if err != nil {
		t.Fatalf("ParseText: %v", err)
	}
	hosts := map[string]Host{}
	for _, host := range result.Hosts {
		hosts[host.Alias] = host
	}
	if _, ok := hosts["from-include"]; ok {
		t.Fatalf("pasted text followed an Include to a file on this machine")
	}
	found := false
	for _, diagnostic := range result.Diagnostics {
		if diagnostic.Code == "include-not-read" && strings.Contains(diagnostic.Message, included) && diagnostic.Source == TextSource+":1" {
			found = true
		}
	}
	if !found {
		t.Errorf("skipped Include not reported with its line: %+v", result.Diagnostics)
	}
	web := hosts["web"]
	if web.Hostname != "web.example.com" || web.Username != "deploy" || len(web.IdentityFiles) != 0 || web.AuthMethod != "key" {
		t.Errorf("web = %+v, want the host without identity files, marked as key auth", web)
	}
	if !hasWarning(web.Warnings, keyPath) {
		t.Errorf("dropped IdentityFile not reported on the host: %v", web.Warnings)
	}
	// The path stays as written: ~ belongs to the machine the text came from, not to this one.
	if plain := hosts["plain"]; !hasWarning(plain.Warnings, "~/.ssh/id_other") {
		t.Errorf("plain warnings = %v, want the IdentityFile as written", plain.Warnings)
	}
	if jump := hosts["10.1.1.1"]; !jump.GeneratedJump || jump.Port != 2200 || jump.Username != "ops" {
		t.Errorf("generated jump = %+v", jump)
	}
	preview := PreviewSSHConfigText(result, nil, DefaultLimits)
	if len(preview.Keys) != 0 {
		t.Errorf("pasted text planned keys: %+v", preview.Keys)
	}
	for _, host := range preview.Hosts {
		if host.Action != PlanAdd {
			t.Errorf("%s action = %q: %v", host.Alias, host.Action, host.Warnings)
		}
		if host.Alias == "web" && host.AuthMethod != "key" {
			t.Errorf("web auth method = %q, want key", host.AuthMethod)
		}
	}
}

func TestParseTextSizeLimit(t *testing.T) {
	if _, err := ParseText(strings.Repeat("# filler\n", 200), Limits{MaxFileBytes: 1024}); err == nil {
		t.Fatalf("oversized text accepted")
	}
	if result, err := ParseText("Host a\n  HostName a.example.com\n", Limits{MaxFileBytes: 1024}); err != nil || len(result.Hosts) != 1 {
		t.Fatalf("small text = %+v, %v", result, err)
	}
}
