package provider

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync/atomic"
	"testing"

	"github.com/Hello-CTF/NexTerm/internal/netguard"
	"github.com/Hello-CTF/NexTerm/internal/netguard/netguardtest"
)

func clearProxyEnvironment(t *testing.T) {
	for _, name := range []string{"HTTP_PROXY", "http_proxy", "HTTPS_PROXY", "https_proxy", "ALL_PROXY", "all_proxy", "NO_PROXY", "no_proxy"} {
		t.Setenv(name, "")
	}
}

func TestEgressPolicyOnTheProviderBaseURL(t *testing.T) {
	clearProxyEnvironment(t)
	netguardtest.Run(t, func(ctx context.Context, egress *netguard.Egress, host string, port int) error {
		client, err := NewClient(Config{Kind: KindOpenAI, BaseURL: "http://" + net.JoinHostPort(host, strconv.Itoa(port)) + "/v1", APIKey: "k", Model: "m"}, WithEgress(egress))
		if err != nil {
			return err
		}
		_, err = client.ListModelsDetailed(ctx)
		if netguard.PolicyRefused(err) && ClassifyError(err) != ErrorClassUnknown {
			t.Errorf("a refusal is classified %s, which retries or trips the circuit", ClassifyError(err))
		}
		return err
	})
}

func TestEgressPolicyOnTheProfileProxy(t *testing.T) {
	clearProxyEnvironment(t)
	netguardtest.Run(t, func(ctx context.Context, egress *netguard.Egress, host string, port int) error {
		proxy := "http://" + net.JoinHostPort(host, strconv.Itoa(port))
		client, err := NewClient(Config{Kind: KindOpenAI, BaseURL: "http://8.8.8.8/v1", APIKey: "k", Model: "m", Proxy: &proxy}, WithEgress(egress))
		if err != nil {
			return err
		}
		_, err = client.ListModelsDetailed(ctx)
		return err
	})
}

// The environment's proxy is the operator's: the connection to it is not checked, the provider's host is.
func TestEgressPolicyBehindTheOperatorProxy(t *testing.T) {
	var proxied atomic.Int32
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		proxied.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"data":[{"id":"m"}]}`)
	}))
	defer proxy.Close()
	clearProxyEnvironment(t)
	t.Setenv("HTTP_PROXY", proxy.URL)
	egress := netguardtest.New(&netguardtest.Switches{}, &netguardtest.Resolver{})
	client, err := NewClient(Config{Kind: KindOpenAI, BaseURL: "http://8.8.8.8/v1", APIKey: "k", Model: "m"}, WithEgress(egress))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.ListModelsDetailed(context.Background()); err != nil || proxied.Load() != 1 {
		t.Fatalf("a request through the operator's proxy: %v (proxied %d)", err, proxied.Load())
	}
	client, err = NewClient(Config{Kind: KindOpenAI, BaseURL: "http://169.254.169.254/v1", APIKey: "k", Model: "m"}, WithEgress(egress))
	if err != nil {
		t.Fatal(err)
	}
	_, err = client.ListModelsDetailed(context.Background())
	netguardtest.RequireRefused(t, err, "link-local or cloud metadata address")
	if proxied.Load() != 1 {
		t.Fatal("a refused request reached the proxy")
	}
}

// A name that does not resolve is no decision of the policy: it is a transport failure, retried like any other.
func TestEgressUnresolvedNameIsATransportFailure(t *testing.T) {
	err := &netguard.Error{Host: "ai.example", Reason: netguard.ReasonUnresolved, Err: &net.DNSError{Err: "timeout", Name: "ai.example", IsTimeout: true}}
	if class := ClassifyError((*netguard.Egress)(nil).UserError(context.Background(), err)); class != ErrorClassTransport {
		t.Fatalf("an unresolved name is classified %s", class)
	}
}
