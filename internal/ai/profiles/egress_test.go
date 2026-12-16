package profiles_test

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Hello-CTF/NexTerm/internal/ai/profiles"
	"github.com/Hello-CTF/NexTerm/internal/ai/provider"
	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/netguard/netguardtest"
)

// A client the manager builds for an account counts its lookups against that account, also for a request whose
// context no longer carries it, such as a background job's.
func TestManagerClientsCountLookupsAgainstTheAccount(t *testing.T) {
	for _, name := range []string{"HTTP_PROXY", "http_proxy", "HTTPS_PROXY", "https_proxy", "ALL_PROXY", "all_proxy", "NO_PROXY", "no_proxy"} {
		t.Setenv(name, "")
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"data":[{"id":"m"}]}`)
	}))
	defer server.Close()
	_, port, _ := net.SplitHostPort(server.Listener.Addr().String())
	switches := &netguardtest.Switches{}
	switches.ServerHost.Store(true)
	resolver := &netguardtest.Resolver{}
	resolver.Set("active.test", "127.0.0.1")
	resolver.Set("chosen.test", "127.0.0.1")
	alice := ipc.WithRole(ipc.WithUserID(context.Background(), "alice"), "member")
	manager, err := profiles.NewManager(alice, openStore(t), profiles.WithShared(false), profiles.WithEgress(netguardtest.New(switches, resolver)))
	if err != nil {
		t.Fatal(err)
	}
	overview, err := manager.Save(alice, profiles.Profile{Name: "active", BaseURL: "http://active.test:" + port + "/v1", Model: "m"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := manager.Activate(alice, overview.Profiles[0].ID); err != nil {
		t.Fatal(err)
	}
	overview, err = manager.Save(alice, profiles.Profile{Name: "chosen", BaseURL: "http://chosen.test:" + port + "/v1", Model: "m"})
	if err != nil {
		t.Fatal(err)
	}
	var chosenID string
	for _, profile := range overview.Profiles {
		if profile.Name == "chosen" {
			chosenID = profile.ID
		}
	}
	active, err := manager.ActiveClient(alice)
	if err != nil {
		t.Fatal(err)
	}
	chosen, err := manager.ClientFor(alice, chosenID)
	if err != nil {
		t.Fatal(err)
	}
	unsaved := profiles.Profile{Kind: provider.KindOpenAI, BaseURL: "http://unsaved.test:" + port + "/v1", Model: "m"}.Normalized()
	resolver.Set("unsaved.test", "127.0.0.1")
	refresh, err := provider.NewClient(unsaved.ProviderConfig(), manager.EgressOption(alice))
	if err != nil {
		t.Fatal(err)
	}
	for host, client := range map[string]interface {
		ListModelsDetailed(context.Context) (provider.ModelList, error)
	}{"active.test": active, "chosen.test": chosen, "unsaved.test": refresh} {
		if _, err := client.ListModelsDetailed(context.Background()); err != nil {
			t.Fatalf("%s: %v", host, err)
		}
		if owner, ok := resolver.Owner(host); !ok || owner != "alice" {
			t.Fatalf("the lookup of %s counted against %q (looked up %v), want alice", host, owner, ok)
		}
	}
}
