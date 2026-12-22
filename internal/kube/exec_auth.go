package kube

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"reflect"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/msg"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/runtime/serializer"
	utilnet "k8s.io/apimachinery/pkg/util/net"
	"k8s.io/client-go/pkg/apis/clientauthentication"
	"k8s.io/client-go/pkg/apis/clientauthentication/install"
	clientauthenticationv1 "k8s.io/client-go/pkg/apis/clientauthentication/v1"
	clientauthenticationv1beta1 "k8s.io/client-go/pkg/apis/clientauthentication/v1beta1"
	"k8s.io/client-go/rest"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"
	"k8s.io/client-go/transport"
	"k8s.io/client-go/util/connrotation"
)

const (
	execInfoEnv = "KUBERNETES_EXEC_INFO"
	// execPluginTimeout bounds one run of a credential plugin. It leaves room for a browser or device-code sign-in.
	execPluginTimeout = 5 * time.Minute
	// signInInterval is how often the error output of a plugin that is still running is reported. A plugin that
	// answers sooner, as one with a cached login does, reports nothing.
	signInInterval = 2 * time.Second
)

var (
	execScheme = runtime.NewScheme()
	execCodecs = serializer.NewCodecFactory(execScheme)
	// execAPIVersions are the credential plugin protocol versions, the same ones client-go accepts.
	execAPIVersions = map[string]schema.GroupVersion{
		clientauthenticationv1beta1.SchemeGroupVersion.String(): clientauthenticationv1beta1.SchemeGroupVersion,
		clientauthenticationv1.SchemeGroupVersion.String():      clientauthenticationv1.SchemeGroupVersion,
	}
)

func init() { install.Install(execScheme) }

// execAuth signs requests in with the credential of a kubeconfig exec plugin. It replaces client-go's exec
// authenticator, which offers no way to read the plugin's error output, stop it or choose how it starts, and hooks
// into the same fields of transport.Config: a request wrapper, a client certificate callback and a tracking dialer.
type execAuth struct {
	command     string
	args        []string
	env         []string
	info        string
	interactive clientcmdapi.ExecInteractiveMode
	version     schema.GroupVersion

	baseEnv  func() []string
	signIn   func(ipc.KubeSignInEvent)
	timeout  time.Duration
	interval time.Duration
	now      func() time.Time
	// life ends with the service and stops a running plugin.
	life  context.Context
	conns *connrotation.ConnectionTracker

	mu sync.Mutex
	// creds is the last credential; stale marks one the API server refused.
	creds *execCredentials
	stale bool
	// flight is the run callers wait for; last is the most recent run, which a new one lets end first.
	flight, last *execFlight
	assets       []string
}

type execCredentials struct {
	token   string
	cert    *tls.Certificate
	expires time.Time
}

// execFlight is one run of the plugin, shared by every request that needs its credential.
type execFlight struct {
	done    chan struct{}
	cancel  context.CancelFunc
	waiters int
	stderr  *capture
	creds   *execCredentials
	err     error
}

// newExecAuth prepares the plugin of a rest config whose proxy and server are final; both are part of the cluster
// information a plugin may ask for. key identifies plugins that give the same credential.
func newExecAuth(life context.Context, config *rest.Config, policy Policy) (auth *execAuth, key string, err error) {
	provider := config.ExecProvider
	version, ok := execAPIVersions[provider.APIVersion]
	if !ok {
		return nil, "", ipc.NewError(ipc.CodeBadParam, msg.Sprintf("The kubeconfig's credential plugin uses an unsupported API version: %s", provider.APIVersion))
	}
	request := &clientauthentication.ExecCredential{}
	if provider.ProvideClusterInfo {
		request.Spec.Cluster, err = rest.ConfigToExecCluster(config)
		if err != nil {
			return nil, "", ipc.BadParam(msg.Errorf("The Kubernetes client configuration is invalid: %w", err))
		}
	}
	info, err := runtime.Encode(execCodecs.LegacyCodec(version), request)
	if err != nil {
		return nil, "", ipc.BadParam(msg.Errorf("The Kubernetes client configuration is invalid: %w", err))
	}
	auth = &execAuth{
		command: provider.Command, args: slices.Clone(provider.Args), env: execEnvPairs(provider.Env),
		info: strings.TrimSpace(string(info)), interactive: provider.InteractiveMode, version: version,
		baseEnv: policy.ExecEnv, signIn: policy.SignIn, timeout: execPluginTimeout, interval: signInInterval, now: time.Now,
		life: life, conns: connrotation.NewConnectionTracker(),
	}
	if auth.baseEnv == nil {
		auth.baseEnv = os.Environ
	}
	identity, _ := json.Marshal([]any{provider.APIVersion, auth.command, auth.args, auth.env, auth.info, auth.interactive})
	return auth, string(identity), nil
}

// configure adds the plugin's credential to a transport.
func (a *execAuth) configure(config *transport.Config) {
	config.Wrap(func(base http.RoundTripper) http.RoundTripper { return &execRoundTripper{auth: a, base: base} })
	config.TLS.GetCertHolder = &transport.GetCertHolder{GetCert: a.certificate}
	dial := (&net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second}).DialContext
	if config.DialHolder != nil {
		dial = config.DialHolder.Dial
	}
	// Tracked connections are closed when the client certificate changes.
	config.DialHolder = &transport.DialHolder{Dial: connrotation.NewDialerWithTracker(dial, a.conns).DialContext}
}

// certificate is the client certificate of the credential the request being sent has just obtained. A handshake has
// no context to cancel a plugin with, so it never starts one.
func (a *execAuth) certificate() (*tls.Certificate, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.creds == nil {
		return nil, nil
	}
	return a.creds.cert, nil
}

type execRoundTripper struct {
	auth *execAuth
	base http.RoundTripper
}

var _ utilnet.RoundTripperWrapper = (*execRoundTripper)(nil)

func (r *execRoundTripper) WrappedRoundTripper() http.RoundTripper { return r.base }

func (r *execRoundTripper) RoundTrip(request *http.Request) (*http.Response, error) {
	if request.Header.Get("Authorization") != "" {
		return r.base.RoundTrip(request)
	}
	creds, err := r.auth.credentials(request.Context())
	if err != nil {
		if request.Body != nil {
			_ = request.Body.Close()
		}
		return nil, err
	}
	if creds.token != "" {
		request = utilnet.CloneRequest(request)
		request.Header.Set("Authorization", "Bearer "+creds.token)
	}
	response, err := r.base.RoundTrip(request)
	if err == nil && response.StatusCode == http.StatusUnauthorized {
		r.auth.reject(creds)
	}
	return response, err
}

// reject drops a credential the API server refused, so the next request runs the plugin once more. client-go runs
// it before returning the refusal; here it waits for a request that has its full time for a sign-in. Late refusals
// of a credential that was replaced meanwhile change nothing.
func (a *execAuth) reject(creds *execCredentials) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.creds == creds {
		a.stale = true
	}
}

// credentials returns the cached credential or waits for the plugin. Concurrent callers share one run. The run is
// stopped when its last caller cancels. A caller whose deadline passes leaves it running up to the plugin timeout:
// the user may be signing in right now, and the overview's short deadline would otherwise open a login page on
// every refresh.
func (a *execAuth) credentials(ctx context.Context) (*execCredentials, error) {
	a.mu.Lock()
	if a.creds != nil && !a.stale && (a.creds.expires.IsZero() || !a.now().After(a.creds.expires)) {
		defer a.mu.Unlock()
		return a.creds, nil
	}
	if a.flight == nil {
		if err := ctx.Err(); err != nil {
			a.mu.Unlock()
			return nil, err
		}
		runCtx, cancel := context.WithTimeout(a.life, a.timeout)
		flight := &execFlight{done: make(chan struct{}), cancel: cancel, stderr: &capture{limit: maxPluginOutput, tail: true}}
		previous := a.last
		a.flight, a.last = flight, flight
		go a.fly(runCtx, flight, previous)
	}
	flight := a.flight
	flight.waiters++
	a.mu.Unlock()

	select {
	case <-flight.done:
		return flight.creds, flight.err
	case <-ctx.Done():
	}
	a.mu.Lock()
	flight.waiters--
	if flight.waiters == 0 && errors.Is(ctx.Err(), context.Canceled) {
		flight.cancel()
		if a.flight == flight {
			a.flight = nil
		}
	}
	a.mu.Unlock()
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return nil, pluginError(ipc.CodeTimeout, msg.Sprintf("The Kubernetes credential plugin %s has not finished signing in yet; finish the sign-in, then try again", a.command), flight.stderr.text(), ctx.Err())
	}
	return nil, ctx.Err()
}

func (a *execAuth) fly(ctx context.Context, flight, previous *execFlight) {
	defer close(flight.done)
	defer flight.cancel()
	if previous != nil {
		<-previous.done
	}
	flight.creds, flight.err = a.fetch(ctx, flight.stderr)
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.flight != flight {
		return // cancelled; a newer run may already be waiting
	}
	a.flight = nil
	if flight.err != nil {
		return
	}
	old := a.creds
	a.creds, a.stale = flight.creds, false
	if old != nil && !reflect.DeepEqual(old.cert, flight.creds.cert) {
		a.conns.CloseAll()
	}
}

// fetch runs the plugin and reads its credential.
func (a *execAuth) fetch(ctx context.Context, stderr *capture) (*execCredentials, error) {
	if a.interactive == clientcmdapi.AlwaysExecInteractiveMode {
		return nil, pluginError(ipc.CodeUnsupported, msg.Sprintf("The Kubernetes credential plugin %s needs a terminal, which it cannot have here; set its interactiveMode to IfAvailable or Never", a.command), "", nil)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	env := append(pluginBaseEnv(a.baseEnv()), a.env...)
	env = append(env, execInfoEnv+"="+a.info)
	stop := a.reportSignIn(stderr)
	stdout, err := runPlugin(ctx, a.command, a.args, env, stderr)
	stop()
	if err != nil {
		return nil, a.runError(ctx, err, stderr.text())
	}
	creds, err := parseExecCredential(stdout, a.version)
	if err != nil {
		return nil, pluginError(ipc.CodeIO, msg.Sprintf("The Kubernetes credential plugin %s did not return a usable credential", a.command), stderr.text(), err)
	}
	return creds, nil
}

func (a *execAuth) runError(ctx context.Context, err error, output string) error {
	var exit pluginExitError
	var unsafe *unsafeBatchError
	switch {
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		return pluginError(ipc.CodeTimeout, msg.Sprintf("The Kubernetes credential plugin %s did not finish in time and was stopped; reconnect to sign in again", a.command), output, err)
	case ctx.Err() != nil:
		return ctx.Err()
	case errors.As(err, &exit):
		return pluginError(ipc.CodeIO, msg.Sprintf("The Kubernetes credential plugin %s failed with exit code %d", a.command, int(exit)), output, err)
	case errors.As(err, &unsafe):
		return unsafe.ipcError(a.command)
	case errors.Is(err, os.ErrNotExist), errors.Is(err, errPluginNotFound):
		if hasPathSeparator(a.command) {
			return pluginError(ipc.CodeIO, msg.Sprintf("The Kubernetes credential plugin %s does not exist; install it or correct its path in the kubeconfig, then reconnect", a.command), "", err)
		}
		return pluginError(ipc.CodeIO, msg.Sprintf("The Kubernetes credential plugin %s was not found in your PATH; install it, or write its absolute path in the kubeconfig, then reconnect", a.command), "", err)
	}
	return pluginError(ipc.CodeIO, msg.Sprintf("The Kubernetes credential plugin %s could not be started: %v", a.command, err), "", err)
}

// reportSignIn reports the error output of a plugin that keeps running, which is where plugins print the device code
// or address of a sign-in. The returned stop reports the end if anything was reported.
func (a *execAuth) reportSignIn(stderr *capture) (stop func()) {
	if a.signIn == nil {
		return func() {}
	}
	quit, ended := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(ended)
		ticker := time.NewTicker(a.interval)
		defer ticker.Stop()
		reported := false
		for {
			select {
			case <-quit:
				if reported {
					a.signIn(ipc.KubeSignInEvent{AssetIDs: a.assetIDs(), Command: a.command, Done: true})
				}
				return
			case <-ticker.C:
				if output := stderr.text(); output != "" {
					a.signIn(ipc.KubeSignInEvent{AssetIDs: a.assetIDs(), Command: a.command, Output: output})
					reported = true
				}
			}
		}
	}()
	return func() {
		close(quit)
		<-ended
	}
}

func (a *execAuth) use(assetID string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if !slices.Contains(a.assets, assetID) {
		a.assets = append(a.assets, assetID)
	}
}

func (a *execAuth) assetIDs() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Clone(a.assets)
}

// pluginBaseEnv is the user's environment without NexTerm's own variables, which can hold its passwords and keys.
func pluginBaseEnv(env []string) []string {
	kept := make([]string, 0, len(env)+8)
	for _, entry := range env {
		name, _, _ := strings.Cut(entry, "=")
		name = strings.ToUpper(name)
		if !strings.HasPrefix(name, "NEXTERM_") && name != execInfoEnv {
			kept = append(kept, entry)
		}
	}
	return kept
}

// parseExecCredential reads the ExecCredential a plugin printed. Its errors never quote the output, which holds the
// credential; decoder errors may, so they are dropped.
func parseExecCredential(stdout []byte, version schema.GroupVersion) (*execCredentials, error) {
	credential := &clientauthentication.ExecCredential{}
	_, kind, err := execCodecs.UniversalDecoder(version).Decode(stdout, nil, credential)
	if err != nil {
		return nil, errors.New("the output is not an ExecCredential")
	}
	if kind.Group != version.Group || kind.Version != version.Version {
		return nil, fmt.Errorf("the output has another API version than %s", version)
	}
	status := credential.Status
	switch {
	case status == nil:
		return nil, errors.New("the output has no status")
	case status.Token == "" && status.ClientCertificateData == "" && status.ClientKeyData == "":
		return nil, errors.New("the output has neither a token nor a certificate")
	case (status.ClientCertificateData == "") != (status.ClientKeyData == ""):
		return nil, errors.New("the output has only one of certificate and key")
	}
	creds := &execCredentials{token: status.Token}
	if status.ExpirationTimestamp != nil {
		creds.expires = status.ExpirationTimestamp.Time
	}
	if status.ClientCertificateData != "" {
		cert, err := tls.X509KeyPair([]byte(status.ClientCertificateData), []byte(status.ClientKeyData))
		if err != nil {
			return nil, errors.New("the client certificate and key cannot be used")
		}
		if cert.Leaf, err = x509.ParseCertificate(cert.Certificate[0]); err != nil {
			return nil, errors.New("the client certificate cannot be read")
		}
		creds.cert = &cert
	}
	return creds, nil
}

// ExecPluginFailureKind marks the error of a credential plugin that ran and failed or is still running.
const ExecPluginFailureKind = "kube_exec_plugin_failure"

// execPluginFailureDetail is the detail of a plugin error, whose message holds the summary and the plugin's output.
type execPluginFailureDetail struct {
	Kind    string `json:"kind"`
	summary string
}

// pluginError builds the error of a plugin. output is the plugin's own text, already made safe to show.
func pluginError(code ipc.Code, summary, output string, cause error) *ipc.Error {
	message := summary
	if output != "" {
		message = msg.Sprintf("%s. Error output: %s", summary, output)
	}
	return ipc.WrapError(code, message, cause).WithDetail(execPluginFailureDetail{Kind: ExecPluginFailureKind, summary: summary})
}

// pluginFailure finds the error of a credential plugin in an error chain.
func pluginFailure(err error) (*ipc.Error, bool) {
	var failure *ipc.Error
	if !errors.As(err, &failure) {
		return nil, false
	}
	_, ok := failure.Detail.(execPluginFailureDetail)
	return failure, ok
}

// WithoutPluginOutput drops a credential plugin's own output from its error, for readers other than the user: the
// text is whatever the program printed and may hold a sign-in code.
func WithoutPluginOutput(err error) error {
	if failure, ok := pluginFailure(err); ok {
		return ipc.NewError(failure.Code, failure.Detail.(execPluginFailureDetail).summary)
	}
	return err
}
