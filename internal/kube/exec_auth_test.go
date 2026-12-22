package kube

import (
	"bufio"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"log"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/ipc"
)

// pluginHelperArg makes this test binary act as a credential plugin: it connects to the test, says how it was started
// and does what the test tells it.
const pluginHelperArg = "kube-exec-plugin-helper"

func TestMain(m *testing.M) {
	if len(os.Args) > 2 && os.Args[1] == pluginHelperArg {
		os.Exit(pluginHelper(os.Args[2], len(os.Args) > 3 && os.Args[3] == "child"))
	}
	// A helper built with the race detector would otherwise sleep for a second before it exits.
	_ = os.Setenv("GORACE", strings.TrimSpace(os.Getenv("GORACE")+" atexit_sleep_ms=0"))
	os.Exit(m.Run())
}

type helperHello struct {
	Child bool     `json:"child"`
	Args  []string `json:"args"`
	Env   []string `json:"env"`
	Stdin string   `json:"stdin"`
}

type helperCommand struct {
	Op   string `json:"op"`
	Text string `json:"text"`
	Code int    `json:"code"`
}

func pluginHelper(address string, child bool) int {
	conn, err := net.Dial("tcp", address)
	if err != nil {
		return 90
	}
	hello := helperHello{Child: child, Args: os.Args[1:], Env: os.Environ()}
	if !child {
		data, _ := io.ReadAll(os.Stdin)
		hello.Stdin = string(data)
	}
	reply := json.NewEncoder(conn)
	_ = reply.Encode(hello)
	commands := json.NewDecoder(conn)
	for {
		var command helperCommand
		if commands.Decode(&command) != nil {
			return 91
		}
		switch command.Op {
		case "stdout":
			_, _ = os.Stdout.WriteString(command.Text)
		case "stderr":
			_, _ = os.Stderr.WriteString(command.Text)
		case "spawn":
			cmd := exec.Command(os.Args[0], pluginHelperArg, address, "child")
			cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
			if cmd.Start() != nil {
				return 92
			}
		case "ping":
			_ = reply.Encode("pong")
		case "exit":
			return command.Code
		}
	}
}

const testWait = 30 * time.Second

// pluginHost talks to the helpers a test starts.
type pluginHost struct {
	t       *testing.T
	address string
	runs    chan *helperRun
}

type helperRun struct {
	t     *testing.T
	conn  net.Conn
	lines *bufio.Scanner
	hello helperHello
}

func newPluginHost(t *testing.T) *pluginHost {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	host := &pluginHost{t: t, address: listener.Addr().String(), runs: make(chan *helperRun, 64)}
	t.Cleanup(func() { _ = listener.Close() })
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			// Ends a helper the test left running.
			t.Cleanup(func() { _ = conn.Close() })
			run := &helperRun{t: t, conn: conn, lines: bufio.NewScanner(conn)}
			run.lines.Buffer(nil, 1<<20)
			if run.lines.Scan() && json.Unmarshal(run.lines.Bytes(), &run.hello) == nil {
				host.runs <- run
			}
		}
	}()
	return host
}

func (h *pluginHost) next() *helperRun {
	h.t.Helper()
	select {
	case run := <-h.runs:
		return run
	case <-time.After(testWait):
		h.t.Fatal("no plugin was started")
		return nil
	}
}

func (h *pluginHost) none() {
	h.t.Helper()
	select {
	case <-h.runs:
		h.t.Fatal("the plugin ran again")
	default:
	}
}

func (r *helperRun) do(op, text string, code int) {
	r.t.Helper()
	if err := json.NewEncoder(r.conn).Encode(helperCommand{Op: op, Text: text, Code: code}); err != nil {
		r.t.Fatalf("helper %s: %v", op, err)
	}
}

func (r *helperRun) answer(credential string) {
	r.t.Helper()
	r.do("stdout", credential, 0)
	r.do("exit", "", 0)
}

// ended waits for the helper process to be gone.
func (r *helperRun) ended() {
	r.t.Helper()
	_ = r.conn.SetReadDeadline(time.Now().Add(testWait))
	if _, err := r.conn.Read(make([]byte, 1)); errors.Is(err, os.ErrDeadlineExceeded) || err == nil {
		r.t.Fatalf("the process is still running: %v", err)
	}
}

func (r *helperRun) env(name string) (string, bool) {
	for _, entry := range r.hello.Env {
		if key, value, _ := strings.Cut(entry, "="); key == name {
			return value, true
		}
	}
	return "", false
}

func credentialJSON(version, token string, extra map[string]string) string {
	status := map[string]string{}
	if token != "" {
		status["token"] = token
	}
	for key, value := range extra {
		status[key] = value
	}
	data, _ := json.Marshal(map[string]any{"apiVersion": "client.authentication.k8s.io/" + version, "kind": "ExecCredential", "status": status})
	return string(data)
}

// pluginAsset is a cluster at server that signs in with the helper. more is YAML added to the exec entry.
func pluginAsset(host *pluginHost, id, server, caPEM, more string) Asset {
	if !strings.Contains(more, "apiVersion:") {
		more += ", apiVersion: client.authentication.k8s.io/v1"
	}
	kubeconfig := fmt.Sprintf(`apiVersion: v1
kind: Config
clusters:
- name: c
  cluster: {server: %q, certificate-authority-data: %s}
contexts:
- name: ctx
  context: {cluster: c, user: u}
users:
- name: u
  user:
    exec: {command: %q, args: [%s, %q]%s}
`, server, base64.StdEncoding.EncodeToString([]byte(caPEM)), os.Args[0], pluginHelperArg, host.address, more)
	return Asset{ID: id, Name: id, Version: "1", Kind: AssetKind, AuthKind: AuthKubeconfig, Secret: kubeconfig, Options: Options{Context: "ctx"}}
}

type approveAll struct{}

func (approveAll) ExecPluginApproved(context.Context, string) (bool, error) { return true, nil }
func (approveAll) ApproveExecPlugin(context.Context, string) error          { return nil }

func pluginPolicy() Policy {
	return Policy{LocalKubeconfig: true, Approvals: approveAll{}, ExecPath: func() string { return os.Getenv("PATH") }}
}

type assetResolver map[string]Asset

func (r assetResolver) ResolveKubeAsset(_ context.Context, id string) (Asset, error) {
	return r[id], nil
}

func newPluginService(t *testing.T, policy Policy, assets ...Asset) *Service {
	t.Helper()
	resolver := assetResolver{}
	for _, asset := range assets {
		resolver[asset.ID] = asset
	}
	service := NewService(resolver, WithPolicy(policy))
	t.Cleanup(func() { _ = service.Close() })
	return service
}

func connected(t *testing.T, service *Service, id string) *client {
	t.Helper()
	_, c, err := service.connect(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// tokenServer accepts the token set last and lists one namespace.
type tokenServer struct {
	*httptest.Server
	mu    sync.Mutex
	token string
	// arrived and held are set while requests are held back.
	arrived, held chan struct{}
}

func newTokenServer(t *testing.T, token string) *tokenServer {
	t.Helper()
	server := &tokenServer{token: token}
	server.Server = httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		server.mu.Lock()
		want, arrived, held := "Bearer "+server.token, server.arrived, server.held
		server.mu.Unlock()
		if held != nil {
			arrived <- struct{}{}
			<-held
		}
		if r.Header.Get("Authorization") != want {
			status(w, http.StatusUnauthorized, "Unauthorized")
			return
		}
		writeJSON(w, map[string]any{"items": []any{map[string]any{"metadata": map[string]any{"name": "default"}}}})
	}))
	server.Config.ErrorLog = log.New(io.Discard, "", 0)
	server.StartTLS()
	t.Cleanup(server.Close)
	return server
}

func (s *tokenServer) accept(token string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.token = token
}

// hold keeps requests waiting until release and reports each on arrived.
func (s *tokenServer) hold() (arrived <-chan struct{}, release func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.arrived, s.held = make(chan struct{}, 64), make(chan struct{})
	held := s.held
	return s.arrived, func() {
		s.mu.Lock()
		s.arrived, s.held = nil, nil
		s.mu.Unlock()
		close(held)
	}
}

func serverCA(server *httptest.Server) string {
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw}))
}

type outcome struct {
	names []string
	err   error
}

func namespaces(ctx context.Context, service *Service, id string) <-chan outcome {
	result := make(chan outcome, 1)
	go func() {
		names, err := service.Namespaces(ctx, id)
		result <- outcome{names, err}
	}()
	return result
}

func await[T any](t *testing.T, results <-chan T) T {
	t.Helper()
	select {
	case result := <-results:
		return result
	case <-time.After(testWait):
		t.Fatal("no result")
		panic("unreachable")
	}
}

func succeed(t *testing.T, results <-chan outcome) {
	t.Helper()
	if result := await(t, results); result.err != nil || !slices.Equal(result.names, []string{"default"}) {
		t.Fatalf("namespaces = %v, %v", result.names, result.err)
	}
}

func failed(t *testing.T, results <-chan outcome) *ipc.Error {
	t.Helper()
	result := await(t, results)
	failure, ok := pluginFailure(result.err)
	if !ok {
		t.Fatalf("err = %v, want a plugin failure", result.err)
	}
	return failure
}

func TestExecPluginEnvironmentAndCredential(t *testing.T) {
	host := newPluginHost(t)
	server := newTokenServer(t, "tok-1")
	policy := pluginPolicy()
	policy.ExecEnv = func() []string {
		return append(os.Environ(), "PLUGIN_BASE=shell", "PLUGIN_BOTH=shell", "NEXTERM_DB_DSN=secret", "nexterm_admin_password=secret", execInfoEnv+"=stale")
	}
	service := newPluginService(t, policy, pluginAsset(host, "c", server.URL, serverCA(server.Server), ", provideClusterInfo: true, env: [{name: PLUGIN_BOTH, value: kubeconfig}]"))
	result := namespaces(context.Background(), service, "c")
	run := host.next()
	for name, want := range map[string]string{"PLUGIN_BASE": "shell", "PLUGIN_BOTH": "kubeconfig", "PATH": os.Getenv("PATH")} {
		if got, _ := run.env(name); got != want {
			t.Fatalf("%s = %q, want %q", name, got, want)
		}
	}
	for _, entry := range run.hello.Env {
		if strings.HasPrefix(strings.ToUpper(entry), "NEXTERM_") {
			t.Fatalf("NexTerm's own variable was passed on: %s", entry)
		}
	}
	if run.hello.Stdin != "" {
		t.Fatalf("stdin = %q", run.hello.Stdin)
	}
	info, _ := run.env(execInfoEnv)
	var request struct {
		APIVersion, Kind string
		Spec             struct {
			Interactive bool
			Cluster     struct {
				Server string
				CA     []byte `json:"certificate-authority-data"`
			}
		}
	}
	if err := json.Unmarshal([]byte(info), &request); err != nil {
		t.Fatalf("%s = %q: %v", execInfoEnv, info, err)
	}
	if request.APIVersion != "client.authentication.k8s.io/v1" || request.Kind != "ExecCredential" || request.Spec.Interactive ||
		request.Spec.Cluster.Server != server.URL || string(request.Spec.Cluster.CA) != serverCA(server.Server) {
		t.Fatalf("exec info = %s", info)
	}
	run.answer(credentialJSON("v1", "tok-1", nil))
	succeed(t, result)
	// The credential has no expiry, so it is kept.
	succeed(t, namespaces(context.Background(), service, "c"))
	host.none()
}

func TestExecPluginFailureShowsItsErrorOutput(t *testing.T) {
	host := newPluginHost(t)
	service := newPluginService(t, pluginPolicy(), pluginAsset(host, "c", "https://127.0.0.1:1", serverCA(newTokenServer(t, "").Server), ""))
	result := namespaces(context.Background(), service, "c")
	run := host.next()
	if _, found := run.env(execInfoEnv); !found {
		t.Fatal("no exec info")
	}
	run.do("stdout", "stdout-secret", 0)
	run.do("stderr", "\x1b[31mSSO session expired (HTTP 401)\x1b[0m\r\nRun \u202eaws sso login\n", 0)
	run.do("exit", "", 7)
	failure := failed(t, result)
	if !strings.Contains(failure.Message, "failed with exit code 7. Error output: SSO session expired (HTTP 401)\nRun aws sso login") {
		t.Fatalf("message = %q", failure.Message)
	}
	if strings.Contains(failure.Error(), "stdout-secret") {
		t.Fatalf("stdout is in the error: %v", failure)
	}
	if stripped := WithoutPluginOutput(failure).Error(); strings.Contains(stripped, "SSO") || !strings.Contains(stripped, "exit code 7") {
		t.Fatalf("without output = %q", stripped)
	}
	host.none()
}

func TestExecPluginRejectsUnusableCredentialsWithoutQuotingThem(t *testing.T) {
	host := newPluginHost(t)
	server := newTokenServer(t, "tok")
	service := newPluginService(t, pluginPolicy(), pluginAsset(host, "c", server.URL, serverCA(server.Server), ""))
	for name, output := range map[string]string{
		"empty":             "",
		"text":              "secret-token",
		"truncated":         `{"apiVersion":"client.authentication.k8s.io/v1","kind":"ExecCredential","status":{"token":"secret-token"`,
		"wrong type":        `{"apiVersion":"client.authentication.k8s.io/v1","kind":"ExecCredential","status":"secret-token"}`,
		"unknown kind":      `{"apiVersion":"v1","kind":"secret-token"}`,
		"other version":     credentialJSON("v1beta1", "secret-token", nil),
		"no status":         `{"apiVersion":"client.authentication.k8s.io/v1","kind":"ExecCredential"}`,
		"no credential":     credentialJSON("v1", "", nil),
		"certificate only":  credentialJSON("v1", "", map[string]string{"clientCertificateData": "secret-token"}),
		"broken key pair":   credentialJSON("v1", "", map[string]string{"clientCertificateData": "secret-token", "clientKeyData": "secret-token"}),
		"larger than bound": strings.Repeat("secret-token", maxPluginCredential/12+1),
	} {
		result := namespaces(context.Background(), service, "c")
		run := host.next()
		run.answer(output)
		failure := failed(t, result)
		for err := error(failure); err != nil; err = errors.Unwrap(err) {
			if strings.Contains(err.Error(), "secret-token") {
				t.Fatalf("%s: the output is in the error: %v", name, err)
			}
		}
	}
	result := namespaces(context.Background(), service, "c")
	host.next().answer(credentialJSON("v1", "tok", nil))
	succeed(t, result)
}

func TestExecPluginProtocolVersions(t *testing.T) {
	host := newPluginHost(t)
	server := newTokenServer(t, "tok")
	ca := serverCA(server.Server)
	service := newPluginService(t, pluginPolicy(),
		pluginAsset(host, "beta", server.URL, ca, ", apiVersion: client.authentication.k8s.io/v1beta1"),
		pluginAsset(host, "alpha", server.URL, ca, ", apiVersion: client.authentication.k8s.io/v1alpha1"),
		pluginAsset(host, "terminal", server.URL, ca, ", interactiveMode: Always"))
	result := namespaces(context.Background(), service, "beta")
	run := host.next()
	if info, _ := run.env(execInfoEnv); !strings.Contains(info, "client.authentication.k8s.io/v1beta1") {
		t.Fatalf("exec info = %s", info)
	}
	run.answer(credentialJSON("v1beta1", "tok", nil))
	succeed(t, result)
	if err := await(t, namespaces(context.Background(), service, "alpha")).err; ipcCode(err) != ipc.CodeBadParam {
		t.Fatalf("v1alpha1 err = %v", err)
	}
	if err := await(t, namespaces(context.Background(), service, "terminal")).err; ipcCode(err) != ipc.CodeUnsupported {
		t.Fatalf("interactive err = %v", err)
	}
	host.none()
}

func TestConcurrentRequestsShareOnePluginRun(t *testing.T) {
	host := newPluginHost(t)
	server := newTokenServer(t, "tok-1")
	ca := serverCA(server.Server)
	// Two clusters whose kubeconfigs run the same plugin share its sign-in too.
	service := newPluginService(t, pluginPolicy(), pluginAsset(host, "a", server.URL, ca, ""), pluginAsset(host, "b", server.URL, ca, ""))
	auth := connected(t, service, "a").auth
	if connected(t, service, "b").auth != auth {
		t.Fatal("the clusters do not share the plugin")
	}
	const callers = 16
	start := func() []<-chan outcome {
		results := make([]<-chan outcome, callers)
		for i := range results {
			results[i] = namespaces(context.Background(), service, []string{"a", "b"}[i%2])
		}
		return results
	}
	results := start()
	run := host.next()
	waitFor(t, func() bool {
		auth.mu.Lock()
		defer auth.mu.Unlock()
		return auth.flight != nil && auth.flight.waiters == callers
	})
	run.answer(credentialJSON("v1", "tok-1", nil))
	for _, result := range results {
		succeed(t, result)
	}
	host.none()

	// The server refuses the token of requests already under way: together they cause one new run.
	server.accept("tok-2")
	arrived, release := server.hold()
	results = start()
	for range callers {
		await(t, arrived)
	}
	release()
	for _, result := range results {
		if err := await(t, result).err; ipcCode(err) != ipc.CodeForbidden {
			t.Fatalf("refused err = %v", err)
		}
	}
	host.none()
	results = start()
	host.next().answer(credentialJSON("v1", "tok-2", nil))
	for _, result := range results {
		succeed(t, result)
	}
	host.none()
}

// manualDeadline is a context whose deadline passes when the test says so.
type manualDeadline struct {
	context.Context
	done chan struct{}
}

func newManualDeadline() manualDeadline {
	return manualDeadline{context.Background(), make(chan struct{})}
}

func (d manualDeadline) Done() <-chan struct{} { return d.done }

func (d manualDeadline) Err() error {
	select {
	case <-d.done:
		return context.DeadlineExceeded
	default:
		return nil
	}
}

func waitFor(t *testing.T, condition func() bool) {
	t.Helper()
	deadline := time.Now().Add(testWait)
	for !condition() {
		if time.Now().After(deadline) {
			t.Fatal("condition not reached")
		}
		time.Sleep(time.Millisecond)
	}
}

func TestLateRefusalKeepsTheNewCredential(t *testing.T) {
	host := newPluginHost(t)
	server := newTokenServer(t, "tok-1")
	service := newPluginService(t, pluginPolicy(), pluginAsset(host, "c", server.URL, serverCA(server.Server), ""))
	auth := connected(t, service, "c").auth
	result := namespaces(context.Background(), service, "c")
	host.next().answer(credentialJSON("v1", "tok-1", nil))
	succeed(t, result)
	old, err := auth.credentials(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	auth.reject(old)
	result = namespaces(context.Background(), service, "c")
	host.next().answer(credentialJSON("v1", "tok-1", nil))
	succeed(t, result)
	auth.reject(old)
	succeed(t, namespaces(context.Background(), service, "c"))
	host.none()
}

func TestExpiredCredentialRunsThePluginAgain(t *testing.T) {
	host := newPluginHost(t)
	server := newTokenServer(t, "tok-1")
	service := newPluginService(t, pluginPolicy(), pluginAsset(host, "c", server.URL, serverCA(server.Server), ""))
	auth := connected(t, service, "c").auth
	expires := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
	now := expires.Add(-time.Minute)
	auth.now = func() time.Time { return now }
	result := namespaces(context.Background(), service, "c")
	host.next().answer(credentialJSON("v1", "tok-1", map[string]string{"expirationTimestamp": expires.Format(time.RFC3339)}))
	succeed(t, result)
	succeed(t, namespaces(context.Background(), service, "c"))
	host.none()
	now = expires.Add(time.Second)
	server.accept("tok-2")
	result = namespaces(context.Background(), service, "c")
	host.next().answer(credentialJSON("v1", "tok-2", nil))
	succeed(t, result)
}

func TestCancelledRequestKillsThePluginAndItsChildren(t *testing.T) {
	host := newPluginHost(t)
	server := newTokenServer(t, "tok")
	service := newPluginService(t, pluginPolicy(), pluginAsset(host, "c", server.URL, serverCA(server.Server), ""))
	first, cancelFirst := context.WithCancel(context.Background())
	second, cancelSecond := context.WithCancel(context.Background())
	defer cancelFirst()
	defer cancelSecond()
	firstResult := namespaces(first, service, "c")
	plugin := host.next()
	plugin.do("spawn", "", 0)
	child := host.next()
	if !child.hello.Child {
		t.Fatal("the plugin ran twice")
	}
	secondResult := namespaces(second, service, "c")
	auth := connected(t, service, "c").auth
	waitFor(t, func() bool {
		auth.mu.Lock()
		defer auth.mu.Unlock()
		return auth.flight.waiters == 2
	})
	// The other request still waits, so the plugin keeps running.
	cancelFirst()
	if err := await(t, firstResult).err; !errors.Is(err, context.Canceled) {
		t.Fatalf("first err = %v", err)
	}
	plugin.do("ping", "", 0)
	if !plugin.lines.Scan() {
		t.Fatal("the plugin was stopped while a request waited for it")
	}
	cancelSecond()
	if err := await(t, secondResult).err; !errors.Is(err, context.Canceled) {
		t.Fatalf("second err = %v", err)
	}
	plugin.ended()
	child.ended()
	// A later request starts over.
	result := namespaces(context.Background(), service, "c")
	host.next().answer(credentialJSON("v1", "tok", nil))
	succeed(t, result)
}

func TestHungPluginIsStoppedAtItsTimeout(t *testing.T) {
	host := newPluginHost(t)
	server := newTokenServer(t, "tok")
	service := newPluginService(t, pluginPolicy(), pluginAsset(host, "c", server.URL, serverCA(server.Server), ""))
	connected(t, service, "c").auth.timeout = 50 * time.Millisecond
	failure := failed(t, namespaces(context.Background(), service, "c"))
	if failure.Code != ipc.CodeTimeout || !strings.Contains(failure.Message, "did not finish in time") {
		t.Fatalf("failure = %+v", failure)
	}
}

func TestClosingTheServiceStopsThePlugin(t *testing.T) {
	host := newPluginHost(t)
	server := newTokenServer(t, "tok")
	service := newPluginService(t, pluginPolicy(), pluginAsset(host, "c", server.URL, serverCA(server.Server), ""))
	result := namespaces(context.Background(), service, "c")
	run := host.next()
	_ = service.Close()
	if err := await(t, result).err; err == nil {
		t.Fatal("no error")
	}
	run.ended()
}

func TestSignInPromptIsReportedAndOutlivesADeadline(t *testing.T) {
	host := newPluginHost(t)
	server := newTokenServer(t, "tok")
	events := make(chan ipc.KubeSignInEvent, 1024)
	policy := pluginPolicy()
	policy.SignIn = func(event ipc.KubeSignInEvent) { events <- event }
	service := newPluginService(t, policy, pluginAsset(host, "c", server.URL, serverCA(server.Server), ""))
	connected(t, service, "c").auth.interval = time.Millisecond
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	waiting := namespaces(ctx, service, "c")
	run := host.next()
	run.do("stderr", "Open https://login.example/device and enter ABCD-1234\n", 0)
	event := await(t, events)
	if event.Done || !slices.Equal(event.AssetIDs, []string{"c"}) || event.Output != "Open https://login.example/device and enter ABCD-1234" {
		t.Fatalf("event = %+v", event)
	}

	// A caller with a deadline, such as the overview, reports the prompt and leaves the sign-in running.
	short := newManualDeadline()
	close(short.done)
	result := await(t, namespaces(short, service, "c"))
	if failure, ok := pluginFailure(result.err); !ok || failure.Code != ipc.CodeTimeout || !strings.Contains(errorText(result.err), "ABCD-1234") {
		t.Fatalf("deadline err = %v", result.err)
	}
	run.answer(credentialJSON("v1", "tok", nil))
	succeed(t, waiting)
	for event = await(t, events); !event.Done; event = await(t, events) {
	}
	host.none()
}

func TestDeadlineAloneLeavesTheSignInRunning(t *testing.T) {
	host := newPluginHost(t)
	server := newTokenServer(t, "tok")
	service := newPluginService(t, pluginPolicy(), pluginAsset(host, "c", server.URL, serverCA(server.Server), ""))
	short := newManualDeadline()
	expiring := namespaces(short, service, "c")
	run := host.next()
	close(short.done)
	if failure := failed(t, expiring); failure.Code != ipc.CodeTimeout {
		t.Fatalf("failure = %+v", failure)
	}
	result := namespaces(context.Background(), service, "c")
	run.answer(credentialJSON("v1", "tok", nil))
	succeed(t, result)
	host.none()
}

func TestProcessLeftByAPluginNeitherDelaysNorDiesWithIt(t *testing.T) {
	host := newPluginHost(t)
	server := newTokenServer(t, "tok")
	service := newPluginService(t, pluginPolicy(), pluginAsset(host, "c", server.URL, serverCA(server.Server), ""))
	result := namespaces(context.Background(), service, "c")
	plugin := host.next()
	// The child stands for a browser: it keeps the plugin's output open.
	plugin.do("spawn", "", 0)
	child := host.next()
	plugin.answer(credentialJSON("v1", "tok", nil))
	succeed(t, result)
	child.do("stderr", "still here\n", 0)
	child.do("ping", "", 0)
	if !child.lines.Scan() {
		t.Fatal("the process the plugin left was killed")
	}
}

func clientCertificate(t *testing.T, name string) map[string]string {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: name}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour)}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	return map[string]string{
		"clientCertificateData": string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})),
		"clientKeyData":         string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER})),
	}
}

func TestRotatedClientCertificateUsesNewConnections(t *testing.T) {
	type seen struct{ name, remote string }
	requests := make(chan seen, 16)
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests <- seen{r.TLS.PeerCertificates[0].Subject.CommonName, r.RemoteAddr}
		writeJSON(w, map[string]any{"items": []any{map[string]any{"metadata": map[string]any{"name": "default"}}}})
	}))
	server.TLS = &tls.Config{ClientAuth: tls.RequireAnyClientCert}
	server.EnableHTTP2 = true
	server.Config.ErrorLog = log.New(io.Discard, "", 0)
	server.StartTLS()
	t.Cleanup(server.Close)
	host := newPluginHost(t)
	service := newPluginService(t, pluginPolicy(), pluginAsset(host, "c", server.URL, serverCA(server), ""))
	auth := connected(t, service, "c").auth

	first := clientCertificate(t, "first")
	result := namespaces(context.Background(), service, "c")
	host.next().answer(credentialJSON("v1", "", first))
	succeed(t, result)
	one := await(t, requests)
	renew := func(certificate map[string]string) seen {
		creds, err := auth.credentials(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		auth.reject(creds)
		result := namespaces(context.Background(), service, "c")
		host.next().answer(credentialJSON("v1", "", certificate))
		succeed(t, result)
		return await(t, requests)
	}
	// The same certificate again keeps the connection; another one closes it.
	if same := renew(first); same != one || one.name != "first" {
		t.Fatalf("requests = %+v, %+v", one, same)
	}
	if two := renew(clientCertificate(t, "second")); two.name != "second" || two.remote == one.remote {
		t.Fatalf("after rotation = %+v, before %+v", two, one)
	}
}

func TestStreamsAndForwardsSignInWithThePlugin(t *testing.T) {
	fake, _ := newPortForwardCluster(t)
	host := newPluginHost(t)
	asset := pluginAsset(host, "c", fake.server.URL, fake.caPEM(), "")
	asset.Options.AIRead = true
	service := newPluginService(t, pluginPolicy(), asset)
	auth := connected(t, service, "c").auth
	ctx := context.Background()
	renew := func(call func() error) {
		t.Helper()
		auth.mu.Lock()
		auth.stale = true
		auth.mu.Unlock()
		done := make(chan error, 1)
		go func() { done <- call() }()
		host.next().answer(credentialJSON("v1", fakeToken, nil))
		if err := await(t, done); err != nil {
			t.Fatal(err)
		}
	}
	// Every path runs the plugin itself when it needs a credential.
	renew(func() error {
		sink := newSink()
		if _, err := service.Exec(ctx, "c", "default", "web-1", ExecOptions{Command: []string{"sh"}, TTY: true}, nil, sink); err != nil {
			return err
		}
		if event := sink.next(t); !strings.Contains(string(event.Data), "command=sh") {
			return fmt.Errorf("exec event = %+v", event)
		}
		return nil
	})
	renew(func() error {
		conn, err := service.DialPortForward(ctx, "c", "default", PortForwardEndpoint{Pod: "web-1", Port: 5432})
		if err != nil {
			return err
		}
		return conn.Close()
	})
	renew(func() error {
		sink := newSink()
		if _, err := service.Logs(ctx, "c", "default", "web-1", LogOptions{Container: "app"}, sink); err != nil {
			return err
		}
		if event := sink.next(t); !strings.Contains(string(event.Data), "container=app") {
			return fmt.Errorf("log event = %+v", event)
		}
		return nil
	})
	renew(func() error {
		_, err := service.AILogs(ctx, "c", AILogQuery{Namespace: "default", Pod: "web-1"})
		return err
	})
}

func TestCredentialInTheKubeconfigWinsOverThePlugin(t *testing.T) {
	host := newPluginHost(t)
	server := newTokenServer(t, "static")
	asset := pluginAsset(host, "c", server.URL, serverCA(server.Server), "")
	asset.Secret = strings.Replace(asset.Secret, "    exec:", "    token: static\n    exec:", 1)
	service := newPluginService(t, pluginPolicy(), asset)
	succeed(t, namespaces(context.Background(), service, "c"))
	host.none()
}

func TestRelativePluginPathIsNotRun(t *testing.T) {
	for _, command := range []string{"./plugin", filepath.Join("bin", "plugin")} {
		if _, err := runPlugin(context.Background(), command, nil, nil, &capture{limit: 10}); !errors.Is(err, errPluginNotFound) {
			t.Fatalf("%s: %v", command, err)
		}
	}
}

func TestPlainOutput(t *testing.T) {
	for input, want := range map[string]string{
		"\x1b[1;31mred\x1b[0m text":                "red text",
		"\x1b]8;;https://evil\x07link\x1b]8;;\x07": "link",
		"\x1b]0;title\x1b\\rest":                   "rest",
		"\x1b]unterminated\nnext line":             "next line",
		"10%\r20%\r\ndone":                         "10%\n20%\ndone",
		"a\x00\x07\u200b\u202eb\tc":                "ab\tc",
		"  \n":                                     "",
		"caf\xe9":                                  "caf\uFFFD",
	} {
		if got := plainOutput(input); got != want {
			t.Fatalf("plainOutput(%q) = %q, want %q", input, got, want)
		}
	}
	tail := &capture{limit: 12, tail: true}
	_, _ = tail.Write([]byte("first line\nlast line\n"))
	if got := tail.text(); got != "last line" {
		t.Fatalf("tail = %q", got)
	}
}
