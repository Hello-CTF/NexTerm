package production

import (
	"context"
	"testing"

	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/netguard/netguardtest"
	"github.com/Hello-CTF/NexTerm/internal/voice"
)

// The speech client is built for the account that starts the session, and its lookups count against that account even
// when a later request's context does not carry it.
func TestVoiceCredentialsCountLookupsAgainstTheAccount(t *testing.T) {
	resolver := &netguardtest.Resolver{}
	resolver.Set("speech.test", "8.8.8.8")
	runtime := &voiceRuntime{egress: netguardtest.New(&netguardtest.Switches{}, resolver)}
	key := "k"
	alice := ipc.WithRole(ipc.WithUserID(context.Background(), "alice"), "member")
	credentials, err := runtime.credentials(alice, voice.Settings{Provider: voice.ProviderOpenAI, BaseURL: "https://speech.test/v1"}, &key)
	if err != nil {
		t.Fatal(err)
	}
	if err := credentials.Egress.Check(context.Background(), "speech.test"); err != nil {
		t.Fatal(err)
	}
	if owner, ok := resolver.Owner("speech.test"); !ok || owner != "alice" {
		t.Fatalf("the lookup counted against %q (looked up %v), want alice", owner, ok)
	}
}
