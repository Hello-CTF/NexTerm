package agent

import (
	"context"
	"testing"

	"github.com/Hello-CTF/NexTerm/internal/ai/tools"
)

func TestRunnerResolvesConsoleScopeAndRejectsInvalidOnes(t *testing.T) {
	runner := &Runner{}
	scope, err := runner.resolveScope(context.Background(), "", tools.Scope{Kind: tools.ScopeKindConsole})
	if err != nil || !scope.Console() {
		t.Fatalf("console scope = %+v err=%v", scope, err)
	}
	for _, invalid := range []tools.Scope{
		{Kind: "global"},
		{Kind: tools.ScopeKindConsole, SessionID: "s"},
		{Kind: tools.ScopeKindConsole, AssetID: "a"},
	} {
		if _, err := runner.resolveScope(context.Background(), "", invalid); err == nil {
			t.Errorf("scope %+v accepted", invalid)
		}
	}
	// A configured resolver never sees an invalid scope.
	called := false
	runner.config.ScopeResolver = scopeResolverFunc(func(context.Context, string, tools.Scope) (tools.Scope, error) {
		called = true
		return tools.Scope{}, nil
	})
	if _, err := runner.resolveScope(context.Background(), "", tools.Scope{Kind: "global"}); err == nil || called {
		t.Fatalf("resolver consulted for an invalid scope (called=%v err=%v)", called, err)
	}
}

func TestConversationScopeKindRoundTrips(t *testing.T) {
	scope, err := scopeFromConversation(`{"scope":{"kind":"console"}}`)
	if err != nil || !scope.Console() || scope.SessionID != "" {
		t.Fatalf("restored scope = %+v err=%v", scope, err)
	}
	// Conversations stored before the kind existed keep their host binding.
	legacy, err := scopeFromConversation(`{"scope":{"sessionId":"s","tabId":"t"}}`)
	if err != nil || legacy.Console() || legacy.SessionID != "s" || legacy.TabID != "t" {
		t.Fatalf("legacy scope = %+v err=%v", legacy, err)
	}
}

type scopeResolverFunc func(context.Context, string, tools.Scope) (tools.Scope, error)

func (f scopeResolverFunc) ResolveScope(ctx context.Context, id string, scope tools.Scope) (tools.Scope, error) {
	return f(ctx, id, scope)
}
