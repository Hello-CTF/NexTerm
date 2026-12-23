package logmask

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
)

func testMasker() *Masker {
	m := New(Options{Home: "/Users/alice"})
	m.SetNames([]Name{
		{"asset", "Build Box"}, {"asset", "zeus"}, {"asset", "生产库"}, {"asset", "ssh"}, {"user", "root"}, {"host", "db7.example.com"},
	})
	return m
}

func TestTextHidesPrivateValues(t *testing.T) {
	m := testMasker()
	secrets := []string{"203.0.113.9", "10.1.2.3", "2001:db8", "zeus", "alice", "bob", "生产", "example", "corp-db", "secret",
		"工资", "payroll", "my docs", "build box", "abcdef", "vps", "wiki", "buildhost", "00:11", "10:20:30", "team"}
	for _, in := range []string{
		`SSH dial 10.1.2.3:3389: dial tcp 10.1.2.3:3389: i/o timeout`,
		`dial tcp 192.168.7.5:40000->203.0.113.9:22: read: connection reset by peer`,
		`dial tcp [2001:db8::1]:22: connect: connection refused`,
		`route to 2001:db8:10:20:30:40:50:60 is gone`,
		`station 00:11:22:33:44:55 left`,
		`dial tcp: lookup corp-db on 10.1.2.3:53: no such host`,
		`dial tcp: lookup buildhost: no such host`,
		`buildhost:22 is not reachable`,
		`Post "https://sync.example.com:8443/v1/objects?user=bob": dial tcp: lookup sync.example.com: no such host`,
		`wss://bob:secret@sync.example.com/rpc: bad handshake`,
		`tls: failed to verify certificate: x509: certificate is valid for wiki.example.com, not sync.example.com`,
		`open /home/bob/payroll/工资.xlsx: no such file or directory`,
		`open /Users/alice/payroll/a.txt: no such file or directory`,
		`list /Users/bob/My Docs/vps: permission denied`,
		`open C:\Users\bob\Desktop\secret.txt: Access is denied.`,
		`open \\corp-db\payroll\a.txt: The network path was not found.`,
		`open payroll.xlsx: no such file or directory`,
		`rename /srv/payroll/a /srv/payroll/b: permission denied`,
		`connect alice@zeus: handshake failed`,
		`session for Build Box closed; 连接生产库失败`,
		`host key mismatch SHA256:abcDEF0123456789abcDEF0123456789abcDEF01234 for user bob`,
		`mail bob@example.com rejected`,
		`asset "payroll" not found`,
		`asset 'payroll' not found`,
		`resolve staging target /srv/payroll/secret (owner "", asset:device/01MAGM4JHW6HPDJBX1G6CABXFX): session not found`,
		`db7.example.com refused the key`,
		`copy team/payroll/secret.txt failed`,
		`连接10.1.2.3失败`, `无法连接到203.0.113.9`, `peer tcp/10.1.2.3 lost`, `udp/203.0.113.9`, `via proxy/10.1.2.3`,
		`copy payroll%2Fsecret%20plan.txt`, `"unclosed payroll`, `Permission denied for bob on buildhost`,
		`eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiJwYXlyb2xsIn0.c2lnbmF0dXJl`, `Build\nBox`,
	} {
		out := m.Text(in)
		for _, secret := range secrets {
			if strings.Contains(strings.ToLower(out), secret) {
				t.Errorf("%q still holds %q: %q", in, secret, out)
			}
		}
		if out == Failed {
			t.Errorf("%q was dropped", in)
		}
	}
}

func TestTextKeepsWhatDiagnosisNeeds(t *testing.T) {
	m := testMasker()
	for _, in := range []string{
		`runtime error: index out of range [3] with length 3`,
		`context canceled`,
		`device protocol error (internal): start file watch: couldn't initialize inotify: too many open files`,
		`terminalgrid: resize revision 2 to 149x48: context canceled`,
		`listen 127.0.0.1:8080`, `[::1]:22`, `localhost:5432`,
		`version 2.0.1-rc.3 to v1.4.6`, `AppleWebKit/605.1.15 Version/18.1`, `Chrome/131.0.0.0`,
		`internal/session/tab.go:2520`,
		`github.com/Hello-CTF/NexTerm/internal/session.(*Manager).run`,
		`uptime 1m30.5s at 18:09:23.131`, `2026-01-02T03:04:05.678Z`, `2026-01-02 03:04:05: closed`,
		`p2p leg: ice connectivity failed: connecting canceled by caller`,
		`helper-f87987f4e7131f95`, `/tmp/nexterm-paste-0b9d2c1e-1111-4222-8333-444455556666`,
		`HTTP 502`, `01MAGM4JHW6HPDJBX1G6CABXFX`, `ssh: handshake failed: EOF`, `application/json`, `i/o timeout`,
		`Edg/131.0.0.0`, `libwebkit 2.44.1.1`, `v10.1.2.3`,
		`read /dev/ptmx: input/output error`, `os/signal`, `net/http: aborted`, `goroutine:12 step:3 try:4 phase:2`, `state "reconnecting" to "failed"`,
		`json: cannot unmarshal string into Go struct field Foo.bar of type int`, `invalid character 'x' looking for the beginning of a value`,
		`read: connection reset by peer`, `write: broken pipe`, `terminal_write`, `asset:device/01MAGM4JHW6HPDJBX1G6CABXFX`,
	} {
		if out := m.Text(in); out != in {
			t.Errorf("changed %q to %q", in, out)
		}
	}
}

func TestPlaceholdersAreStableAndSayWhatTheyReplace(t *testing.T) {
	m := testMasker()
	if got, want := m.Text(`dial tcp 10.1.2.3:22: i/o timeout`), `dial tcp <lan-ip-1>:22: i/o timeout`; got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
	if got, want := m.Text(`10.1.2.4 then 10.1.2.3 then 203.0.113.9`), `<lan-ip-2> then <lan-ip-1> then <ip-1>`; got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
	if got := m.Attr("host", "10.1.2.3"); got != "<lan-ip-1>" {
		t.Fatalf("attribute and text disagree: %q", got)
	}
	// A known name inside a path or quotes must not make two different values share a placeholder.
	first, second := m.Text(`open /srv/Build Box a/x.txt: denied`), m.Text(`open /srv/生产库 a/x.txt: denied`)
	if first == second {
		t.Fatalf("two folders became one: %q", first)
	}
	if got := m.Text(`tcp/10.1.2.3, route 10.1.2.4/24`); got != `tcp/<lan-ip-1>, route <lan-ip-2>/24` {
		t.Fatalf("got %q", got)
	}
	if again := m.Text(`dial <lan-ip-1>:22`); again != `dial <lan-ip-1>:22` {
		t.Fatalf("placeholder was masked again: %q", again)
	}
}

func TestAttrMasksWholeValuesByKey(t *testing.T) {
	m := testMasker()
	for _, c := range [][3]string{
		{"host", "buildbox", "<host-1>"},
		{"address", "buildbox:22", "<host-1>:22"},
		{"address", ":3389", ":3389"},
		{"addr", "[::]:3478", "[::]:3478"},
		{"address", "127.0.0.1:80", "127.0.0.1:80"},
		{"user", "deploy", "<user-1>"},
		{"user", "01MAGM4JHW6HPDJBX1G6CABXFX", "01MAGM4JHW6HPDJBX1G6CABXFX"},
		{"user", "local", "local"},
		{"name", "salaries.xlsx", "<name-1>"},
		{"asset", "zeus", "<asset-1>"},
		{"path", "/srv/payroll/a b.txt", "/<name-2>/<name-3>/<name-4>.txt"},
		{"dir", "/Users/alice/Library/Logs", "~/Library/<name-5>"},
		{"path", "/wails/stream/poll", "/wails/stream/poll"},
		{"path", "/assets/index-DwFx1a2b.js", "/assets/index-DwFx1a2b.js"},
		{"cmd", "terminal_write", "terminal_write"},
		{"cmd", "open /srv/payroll", "open /<name-2>/<name-3>"},
		{"state", "db7.example.com", "<host-2>"},
		{"code", "db7.example.com", "<host-2>"},
		{"fqn", "main.Service.Call", "main.Service.Call"},
		{"remote_addr", "buildbox:22", "<host-1>:22"},
		{"hostName", "buildbox", "<host-1>"},
	} {
		if got := m.Attr(c[0], c[1]); got != c[2] {
			t.Errorf("%s=%q became %q, want %q", c[0], c[1], got, c[2])
		}
	}
}

func TestMessageAndCodeStayReadable(t *testing.T) {
	m := testMasker()
	if in := "AI history summary failed; this run trims earlier content instead"; m.Message(in) != in {
		t.Errorf("message changed: %q", m.Message(in))
	}
	// Assets may be called like a word of the app's own messages, which an analysis looks for.
	named := New(Options{})
	named.SetNames([]Name{{"asset", "call"}, {"asset", "page"}, {"group", "web"}, {"host", "capture"}, {"asset", "Build Box"}})
	for _, in := range []string{"ipc call", "page loaded", "the web view process ended; the page is loaded again", "debug capture: worker panicked"} {
		if got := named.Message(in); got != in {
			t.Errorf("message changed: %q", got)
		}
		line := `time=2026-01-02T03:04:05Z level=DEBUG msg="` + in + `" navigation=reload elapsed_ms=2`
		if got := named.LogLine(line); got != line {
			t.Errorf("line changed: %q", got)
		}
		if got := named.Text(in); got == in {
			t.Errorf("free text kept its names: %q", got)
		}
	}
	if got := named.Message("Build Box at 203.0.113.9 is gone"); got != "<asset-3> at <ip-1> is gone" {
		t.Errorf("message: %q", got)
	}
	for _, extra := range []string{"", " component=http"} {
		if got := m.LogLine(`time=2026-01-02T03:04:05Z level=WARN msg="http: panic serving zeus: bad"` + extra); strings.Contains(got, "zeus") {
			t.Errorf("output of a library leaks: %q", got)
		}
	}
	// The output of libraries.
	for _, in := range []string{"http: proxy error: dial tcp: lookup db7.example.com: no such host", "http: proxy error: dial tcp: lookup buildhost: no such host",
		`cannot open "Build Box"`, "zeus is gone"} {
		if got := strings.ToLower(m.Text(in)); strings.Contains(got, "example") || strings.Contains(got, "build") || strings.Contains(got, "zeus") {
			t.Errorf("message leaks: %q", got)
		}
	}
	if got := m.Attr("stack", "panic: open Build Box as bob@example.com via db7.example.com\n\ngoroutine 1 [running]:\nmain.main()\n"); !strings.HasSuffix(got, "\n\ngoroutine 1 [running]:\nmain.main()\n") ||
		strings.Contains(got, "Box") || strings.Contains(got, "example") {
		t.Errorf("stack: %q", got)
	}
	if got := m.Message("connect to 203.0.113.9 as bob@example.com"); strings.Contains(got, "203.0") || strings.Contains(got, "bob") {
		t.Errorf("message leaks: %q", got)
	}
	code := "goroutine 7 [select, 2 minutes]:\ngithub.com/Hello-CTF/NexTerm/internal/session.(*Manager).run(0xc000123)\n\t/home/bob/src/internal/session/tab.go:25 +0x1f\n"
	got := m.Code(code)
	if strings.Contains(got, "bob") || !strings.Contains(got, "session.(*Manager).run(0xc000123)") || !strings.Contains(got, "/src/internal/session/tab.go:25 +0x1f\n") {
		t.Errorf("stack: %q", got)
	}
	// A whole dump must not run out of room for finished parts.
	if m.Code(strings.Repeat(code, 7000)) == Failed {
		t.Error("a large dump was dropped")
	}
}

func TestHostileInputIsDroppedNotLeaked(t *testing.T) {
	m := testMasker()
	for _, in := range []string{"x /\ue000", "\ue000\ue001 /srv/\ue000", strings.Repeat("10.1.2.3 ", 8000), "\xff\xfe 10.1.2.3", `"`, `[`, "a@", "://"} {
		for _, out := range []string{m.Text(in), m.Message(in), m.Code(in), m.Attr("path", in), m.Attr("host", in), m.LogLine(in)} {
			if strings.Contains(out, "10.1.2.3") {
				t.Errorf("%.40q leaked", in)
			}
		}
	}
	if got := m.guard("secret", func(string) string { panic("bug") }); got != Failed {
		t.Errorf("a panic returned %q", got)
	}
}

func TestLogLineMasksAnOlderLog(t *testing.T) {
	m := testMasker()
	got := m.LogLine(`time=2026-01-02T03:04:05.678+08:00 level=WARN msg="asset test login failed" asset=01MAGM4JHW6HPDJBX1G6CABXFX elapsed_ms=12 error="dial tcp 10.1.2.3:22: open \"/srv/payroll\": denied"`)
	want := `time=2026-01-02T03:04:05.678+08:00 level=WARN msg="asset test login failed" asset=01MAGM4JHW6HPDJBX1G6CABXFX elapsed_ms=12 error="dial tcp <lan-ip-1>:22: open \"/<name-1>/<name-2>\": denied"`
	if got != want {
		t.Fatalf("got  %s\nwant %s", got, want)
	}
	if got := m.LogLine("panic near 10.1.2.3"); strings.Contains(got, "10.1.2.3") {
		t.Fatalf("free line leaks: %q", got)
	}
}

func TestSecondPassDoesNotReuseNumbers(t *testing.T) {
	second := New(Options{FirstID: 1001})
	if got := second.Text("<ip-1> and 203.0.113.9"); got != "<ip-1> and <ip-1001>" {
		t.Fatal(got)
	}
}

func TestMaskerIsSafeForConcurrentUse(t *testing.T) {
	m := testMasker()
	var group sync.WaitGroup
	for range 8 {
		group.Go(func() {
			for range 50 {
				if got := m.Text("dial 203.0.113.9:22"); got != "dial <ip-1>:22" {
					t.Error(got)
				}
				m.SetNames([]Name{{"asset", "zeus"}})
			}
		})
	}
	group.Wait()
}

func BenchmarkID(b *testing.B) {
	m := testMasker()
	for b.Loop() {
		m.Attr("session", "01MAGM4JHW6HPDJBX1G6CABXFX")
	}
}

func BenchmarkDialError(b *testing.B) {
	m := testMasker()
	for b.Loop() {
		m.Attr("error", "SSH dial 10.1.2.3:3389: dial tcp 10.1.2.3:3389: i/o timeout. The host did not respond")
	}
}

// Packing masks a recording again, which must not renumber what is masked already.
func TestMaskingTwiceChangesNothing(t *testing.T) {
	m := testMasker()
	line := `time=2026-01-02T03:04:05.678Z level=WARN msg="lost 203.0.113.9" host=buildhost:22 user=deploy dir="/srv/pay roll/x.csv" name="My Box" error="Post \"https://sync.example.com:8443/v1/a?b=c\": open /srv/payroll/list.csv: denied; bob@example.com, deploy@buildhost, asset \"payroll\", open payroll.xlsx: no, copy team/payroll/a.txt; Build Box; dial tcp: lookup buildhost: no such host"`
	once := m.LogLine(line)
	if strings.Contains(once, "pay") || strings.Contains(once, "deploy") || strings.Contains(once, "sync") {
		t.Fatalf("leaks: %s", once)
	}
	if twice := m.LogLine(once); twice != once {
		t.Errorf("same masker:\n%s\n%s", once, twice)
	}
	if later := New(Options{FirstID: 1001}).LogLine(once); later != once {
		t.Errorf("another masker:\n%s\n%s", once, later)
	}
}

// Masking runs while a log line is written, so a long value must not cost more than its length.
func BenchmarkLongValue(b *testing.B) {
	m := testMasker()
	value := strings.Repeat("dial 10.1.2.3:22 at 10:20:30, ", 2000)
	b.SetBytes(int64(len(value)))
	for b.Loop() {
		m.Text(value)
	}
}

func TestTheLongestKnownNameWins(t *testing.T) {
	m := New(Options{})
	m.SetNames([]Name{{"asset", "acme-bank"}, {"asset", "acme-bank-payroll"}, {"asset", "生产"}, {"asset", "生产支付库"},
		{"host", "acme.example"}, {"asset", "Büro"}, {"host", "buildbox"}, {"asset", "peer"}, {"host", "[zeus.test]:2222"}, {"host", "10.1.2.3"}})
	for in, want := range map[string]string{
		"login to acme-bank-payroll failed": "login to <asset-1> failed",
		"acme-bank":                         "<asset-2>",
		"生产支付库 失败":                          "<asset-3> 失败",
		"BÜRO x":                            "<asset-4> x",
		// The rest of a host name around a known host would tell as much as the host.
		"payroll.acme.example down":              "<host-1> down",
		"https://payroll.acme.example/":          "https://<host-1>/",
		"lookup payroll.acme.example: no":        "lookup <host-1>: no",
		"bob@payroll.acme.example":               "<user-1>@<host-1>",
		"backup-buildbox.corp is gone":           "<host-2> is gone",
		"zeus.test:2222":                         "<host-3>:2222",
		"connection reset by peer":               "connection reset by peer",
		"dial 10.1.2.3:22":                       "dial <lan-ip-1>:22",
		"acme-bankers and xacme.example remain ": "acme-bankers and <host-4> remain ",
	} {
		out := m.Text(in)
		if number := regexp.MustCompile(`-\d+>`); number.ReplaceAllString(out, "-N>") != number.ReplaceAllString(want, "-N>") {
			t.Errorf("%q became %q, want %q", in, out, want)
		}
	}
	if whole, attr := m.Text("payroll.acme.example"), m.Attr("host", "payroll.acme.example"); whole != attr {
		t.Errorf("text %q, attribute %q", whole, attr)
	}
}

func TestFoldKeepsPositions(t *testing.T) {
	for _, in := range []string{"İstanbul K\xff\xfeÀ\nẞ", "生产 ABC\t", ""} {
		if out := fold(in); len(out) != len(in) {
			t.Errorf("%q became %q", in, out)
		}
	}
}

func TestALaterTimeOrLevelIsMasked(t *testing.T) {
	m := testMasker()
	if got := m.LogLine(`time=2026-01-02T03:04:05Z level=INFO msg=a time=zeus level=db7.example.com`); got != `time=2026-01-02T03:04:05Z level=INFO msg=a time=<asset-1> level=<host-1>` {
		t.Fatal(got)
	}
	if got := m.LogLine(`time=zeus level=INFO msg=a`); strings.Contains(got, "zeus") {
		t.Fatal(got)
	}
}

// Thousands of assets must not make each log line slower.
func BenchmarkManyNames(b *testing.B) {
	for _, count := range []int{0, 100, 10000} {
		b.Run(strconv.Itoa(count), func(b *testing.B) {
			m := New(Options{})
			names := make([]Name, 0, 2*count)
			for i := range count {
				names = append(names, Name{"asset", fmt.Sprintf("prod-web-%d", i)}, Name{"host", fmt.Sprintf("web%d.corp.example.com", i)})
			}
			m.SetNames(names)
			for b.Loop() {
				m.LogLine(`time=2026-01-02T03:04:05.678+08:00 level=WARN msg="session status" session=01MAGM4JHW6HPDJBX1G6CABXFX status=failed error="dial tcp 10.1.2.3:22: i/o timeout"`)
			}
		})
	}
}
