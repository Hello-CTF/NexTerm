package kube

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/msg"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/rest"
)

const (
	acceptJSON  = "application/json"
	acceptTable = "application/json;as=Table;v=v1;g=meta.k8s.io,application/json"
	// maxResponseBytes bounds one non-streaming response.
	maxResponseBytes = 64 << 20
	requestTimeout   = 30 * time.Second
	discoveryTTL     = 5 * time.Minute
)

// client talks to one cluster with one asset version's credentials.
type client struct {
	base   string
	config *rest.Config
	http   *http.Client

	mu          sync.Mutex
	discovered  *KubeClusterInfo
	discoveryAt time.Time
	kinds       kindResources
}

func newClient(config *rest.Config) (*client, error) {
	httpClient, err := rest.HTTPClientFor(config)
	if err != nil {
		return nil, ipc.BadParam(msg.Errorf("The Kubernetes client configuration is invalid: %w", err))
	}
	return &client{base: strings.TrimRight(config.Host, "/"), config: config, http: httpClient}, nil
}

// APIError is a failed API response with the server's Status message.
type APIError struct {
	Code    int
	Reason  string
	Message string
	// Causes are the Status details, such as the fields of a server-side apply conflict.
	Causes []metav1.StatusCause
}

func (e *APIError) Error() string {
	if e.Message != "" {
		return fmt.Sprintf("kubernetes API %d: %s", e.Code, e.Message)
	}
	return fmt.Sprintf("kubernetes API %d", e.Code)
}

// IPCError maps a client error to an interface error.
func IPCError(err error) error {
	if err == nil {
		return nil
	}
	var ipcErr *ipc.Error
	if errors.As(err, &ipcErr) {
		return err
	}
	var apiErr *APIError
	if errors.As(err, &apiErr) {
		switch apiErr.Code {
		case http.StatusUnauthorized:
			return ipc.WrapError(ipc.CodeForbidden, msg.Sprintf("The cluster rejected the credentials: %s", apiErr.Message), err)
		case http.StatusForbidden:
			return ipc.WrapError(ipc.CodeForbidden, msg.Sprintf("The cluster does not allow this: %s", apiErr.Message), err)
		case http.StatusNotFound:
			return ipc.WrapError(ipc.CodeNotFound, msg.Sprintf("Not found in the cluster: %s", apiErr.Message), err)
		case http.StatusConflict:
			return ipc.WrapError(ipc.Code("conflict"), msg.Sprintf("The object changed in the cluster: %s", apiErr.Message), err)
		}
		return ipc.WrapError(ipc.CodeIO, msg.Sprintf("The Kubernetes API failed: %s", apiErr.Error()), err)
	}
	if pluginErr := credentialPluginError(err); pluginErr != nil {
		return pluginErr
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return ipc.WrapError(ipc.CodeTimeout, msg.T("The Kubernetes API did not answer in time"), err)
	}
	return ipc.WrapError(ipc.CodeIO, msg.Sprintf("Cannot reach the Kubernetes API: %v", err), err)
}

// client-go formats exec credential plugin failures with %v (plugin/pkg/client/auth/exec), so the *exec.Error of a
// missing program and the *exec.ExitError of a failed one do not survive; their messages are matched instead.
const credentialFailurePrefix = "getting credentials: "

var (
	credentialPluginNotFound = regexp.MustCompile(`^exec: executable (.+?) not found`)
	credentialPluginExit     = regexp.MustCompile(`^exec: executable (.+?) failed with (exit code -?\d+)`)
)

// credentialPluginError explains a failed kubeconfig exec credential plugin, or returns nil for other errors.
func credentialPluginError(err error) error {
	text := err.Error()
	index := strings.Index(text, credentialFailurePrefix)
	if index < 0 {
		return nil
	}
	detail := strings.TrimSpace(text[index+len(credentialFailurePrefix):])
	if match := credentialPluginNotFound.FindStringSubmatch(detail); match != nil {
		if hasPathSeparator(match[1]) {
			return ipc.WrapError(ipc.CodeIO, msg.Sprintf("The Kubernetes credential plugin %s does not exist; install it or correct its path in the kubeconfig, then reconnect", match[1]), err)
		}
		return ipc.WrapError(ipc.CodeIO, msg.Sprintf("The Kubernetes credential plugin %s was not found in your PATH; install it, or write its absolute path in the kubeconfig, then reconnect", match[1]), err)
	}
	if match := credentialPluginExit.FindStringSubmatch(detail); match != nil {
		return ipc.WrapError(ipc.CodeIO, msg.Sprintf("The Kubernetes credential plugin %s failed: %v", match[1], match[2]), err)
	}
	if line, _, _ := strings.Cut(detail, "\n"); line != "" {
		detail = line
	}
	return ipc.WrapError(ipc.CodeIO, msg.Sprintf("The Kubernetes credential plugin failed: %v", detail), err)
}

type request struct {
	method      string
	path        string
	query       url.Values
	accept      string
	contentType string
	body        []byte
	// maxBytes bounds the response body; zero is maxResponseBytes.
	maxBytes int
}

// open sends a request and returns the response of a successful status; the caller closes its body.
func (c *client) open(ctx context.Context, r request) (*http.Response, error) {
	target := c.base + r.path
	if len(r.query) > 0 {
		target += "?" + r.query.Encode()
	}
	var body io.Reader
	if r.body != nil {
		body = bytes.NewReader(r.body)
	}
	httpRequest, err := http.NewRequestWithContext(ctx, r.method, target, body)
	if err != nil {
		return nil, err
	}
	accept := r.accept
	if accept == "" {
		accept = acceptJSON
	}
	httpRequest.Header.Set("Accept", accept)
	if r.contentType != "" {
		httpRequest.Header.Set("Content-Type", r.contentType)
	}
	response, err := c.http.Do(httpRequest)
	if err != nil {
		return nil, err
	}
	if response.StatusCode >= 200 && response.StatusCode < 300 {
		return response, nil
	}
	defer response.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(response.Body, 64<<10))
	return nil, responseError(response.StatusCode, data)
}

// maxErrorBody bounds the text kept from an error response that is not a Kubernetes Status. The address may point at
// any HTTPS service, so its pages are not echoed back to the user.
const maxErrorBody = 200

func responseError(code int, data []byte) *APIError {
	apiErr := &APIError{Code: code}
	var status metav1.Status
	if json.Unmarshal(data, &status) == nil && status.Kind == "Status" {
		apiErr.Reason, apiErr.Message = string(status.Reason), status.Message
		if status.Details != nil {
			apiErr.Causes = status.Details.Causes
		}
		return apiErr
	}
	text := strings.ToValidUTF8(strings.TrimSpace(string(data)), "")
	if len(text) > maxErrorBody {
		cut := maxErrorBody
		for cut > 0 && !utf8.RuneStart(text[cut]) {
			cut--
		}
		text = text[:cut] + "…"
	}
	apiErr.Message = strings.TrimSpace(fmt.Sprintf("HTTP %d %s", code, text))
	return apiErr
}

// do sends a request and reads its body.
func (c *client) do(ctx context.Context, r request) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	response, err := c.open(ctx, r)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	limit := maxResponseBytes
	if r.maxBytes > 0 {
		limit = r.maxBytes
	}
	data, err := io.ReadAll(io.LimitReader(response.Body, int64(limit)+1))
	if err != nil {
		return nil, err
	}
	if len(data) > limit {
		return nil, ipc.NewError(ipc.CodeIO, msg.T("The Kubernetes API response is too large"))
	}
	return data, nil
}

func (c *client) getJSON(ctx context.Context, path string, query url.Values, into any) error {
	data, err := c.do(ctx, request{method: http.MethodGet, path: path, query: query})
	if err != nil {
		return err
	}
	return json.Unmarshal(data, into)
}

// resourcePath is the REST path of a resource kind, an object of it, or a subresource of that object.
func resourcePath(ref KubeResourceRef, namespaced bool, namespace, name, subresource string) string {
	var path strings.Builder
	if ref.Group == "" {
		path.WriteString("/api/" + url.PathEscape(ref.Version))
	} else {
		path.WriteString("/apis/" + url.PathEscape(ref.Group) + "/" + url.PathEscape(ref.Version))
	}
	if namespaced && namespace != "" {
		path.WriteString("/namespaces/" + url.PathEscape(namespace))
	}
	path.WriteString("/" + url.PathEscape(ref.Resource))
	if name != "" {
		path.WriteString("/" + url.PathEscape(name))
		if subresource != "" {
			path.WriteString("/" + subresource)
		}
	}
	return path.String()
}
