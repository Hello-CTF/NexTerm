// Package preview backs the in-app browser: it tells the frontend whether a page may be shown in an iframe.
package preview

import (
	"context"
	"fmt"
	"github.com/Hello-CTF/NexTerm/internal/msg"
	"io"
	"net/http"
	"net/url"
	"runtime"
	"strings"
	"time"
)

// Check results.
const (
	StatusEmbeddable  = "embeddable"
	StatusBlocked     = "blocked"
	StatusUnreachable = "unreachable"
)

const (
	checkTimeout  = 5 * time.Second
	maxRedirects  = 5
	maxBodyToRead = 64 << 10
)

// EmbedCheck is the outcome of CheckEmbeddable.
type EmbedCheck struct {
	Status string `json:"status"`
	Reason string `json:"reason,omitempty"`
}

// CheckEmbeddable asks the target which framing policy it sends. The embedding page is the app origin,
// which never matches the target, so any frame-ancestors list blocks it unless a wildcard admits the embedder.
func CheckEmbeddable(ctx context.Context, client *http.Client, rawURL string) (EmbedCheck, error) {
	return checkEmbeddable(ctx, client, rawURL, checkTimeout)
}

func checkEmbeddable(ctx context.Context, client *http.Client, rawURL string, timeout time.Duration) (EmbedCheck, error) {
	return checkEmbeddableOn(ctx, client, rawURL, timeout, runtime.GOOS)
}

func checkEmbeddableOn(ctx context.Context, client *http.Client, rawURL string, timeout time.Duration, goos string) (EmbedCheck, error) {
	target, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || (target.Scheme != "http" && target.Scheme != "https") || target.Hostname() == "" {
		return EmbedCheck{}, msg.New("Only http and https addresses are supported")
	}
	if target.User != nil {
		return EmbedCheck{}, msg.New("The address cannot contain a username or password")
	}

	// A copy keeps the caller's transport but enforces our redirect and cookie policy.
	checker := http.Client{}
	if client != nil {
		checker = *client
	}
	checker.Jar = nil
	checker.Timeout = 0
	checker.CheckRedirect = func(next *http.Request, via []*http.Request) error {
		if len(via) > maxRedirects {
			return msg.New("Too many redirects")
		}
		if next.URL.Scheme != "http" && next.URL.Scheme != "https" {
			return msg.New("Redirected to an unsupported protocol")
		}
		return nil
	}

	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	resp, err := fetchHeaders(ctx, &checker, http.MethodHead, target.String())
	if err != nil || resp.StatusCode == http.StatusMethodNotAllowed || resp.StatusCode == http.StatusNotImplemented {
		if resp != nil {
			_ = resp.Body.Close()
		}
		resp, err = fetchHeaders(ctx, &checker, http.MethodGet, target.String())
		if err != nil {
			return EmbedCheck{Status: StatusUnreachable, Reason: msg.T("Unable to connect to this website")}, nil
		}
	}
	defer resp.Body.Close()
	_, _ = io.CopyN(io.Discard, resp.Body, maxBodyToRead)

	if reason := blockReason(resp.Header, goos); reason != "" {
		return EmbedCheck{Status: StatusBlocked, Reason: reason}, nil
	}
	return EmbedCheck{Status: StatusEmbeddable}, nil
}

func fetchHeaders(ctx context.Context, client *http.Client, method, target string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, target, nil)
	if err != nil {
		return nil, fmt.Errorf("build request: %w", err)
	}
	req.Header.Set("User-Agent", "NexTerm-Preview/1")
	return client.Do(req)
}

func blockReason(header http.Header, goos string) string {
	for _, value := range header.Values("X-Frame-Options") {
		for _, part := range strings.Split(value, ",") {
			switch strings.ToUpper(strings.TrimSpace(part)) {
			case "DENY", "SAMEORIGIN":
				return msg.T("This website refuses embedding through X-Frame-Options")
			}
		}
	}
	for _, value := range header.Values("Content-Security-Policy") {
		for _, policy := range strings.Split(value, ",") {
			if frameAncestorsRestricted(policy, wildcardMatchesEmbedder(goos)) {
				return msg.T("This website refuses embedding through the Content-Security-Policy frame-ancestors directive")
			}
		}
	}
	return ""
}

// wildcardMatchesEmbedder reports whether "*" in frame-ancestors admits the app origin. The wildcard
// does not match non-network schemes such as wails://, so it only helps where the app is served from
// http://wails.localhost (Windows) or https://wails.localhost (Android).
func wildcardMatchesEmbedder(goos string) bool {
	return goos == "windows" || goos == "android"
}

// frameAncestorsRestricted reports whether one policy has a frame-ancestors directive that excludes the
// embedder; wildcard says whether "*" admits it.
func frameAncestorsRestricted(policy string, wildcard bool) bool {
	for _, directive := range strings.Split(policy, ";") {
		fields := strings.Fields(directive)
		if len(fields) == 0 || !strings.EqualFold(fields[0], "frame-ancestors") {
			continue
		}
		for _, source := range fields[1:] {
			if source == "*" && wildcard {
				return false
			}
		}
		return true
	}
	return false
}
