package voice

import (
	"context"
	"net"
	"net/http"
	"strconv"
	"testing"

	"github.com/Hello-CTF/NexTerm/internal/netguard"
	"github.com/Hello-CTF/NexTerm/internal/netguard/netguardtest"
)

func TestEgressPolicyOnTranscriptionServices(t *testing.T) {
	for _, name := range []string{"HTTP_PROXY", "http_proxy", "HTTPS_PROXY", "https_proxy", "ALL_PROXY", "all_proxy"} {
		t.Setenv(name, "")
	}
	get := func(ctx context.Context, credentials Credentials, url string) error {
		client, err := httpClient(credentials)
		if err != nil {
			return err
		}
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
		if err != nil {
			return err
		}
		response, err := client.Do(request)
		if err == nil {
			_ = response.Body.Close()
		}
		return err
	}
	t.Run("base URL", func(t *testing.T) {
		netguardtest.Run(t, func(ctx context.Context, egress *netguard.Egress, host string, port int) error {
			return get(ctx, Credentials{Egress: egress}, "http://"+net.JoinHostPort(host, strconv.Itoa(port))+"/v1/audio/transcriptions")
		})
	})
	t.Run("profile proxy", func(t *testing.T) {
		netguardtest.Run(t, func(ctx context.Context, egress *netguard.Egress, host string, port int) error {
			proxy := "http://" + net.JoinHostPort(host, strconv.Itoa(port))
			return get(ctx, Credentials{Egress: egress, Proxy: &proxy}, "http://8.8.8.8/v1/audio/transcriptions")
		})
	})
}
