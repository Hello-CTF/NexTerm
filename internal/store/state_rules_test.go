package store

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/Hello-CTF/NexTerm/internal/ids"
	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/terminal/staterule"
)

func stateRuleMessage(t *testing.T, err error) string {
	t.Helper()
	var appErr *ipc.Error
	if !errors.As(err, &appErr) || appErr.Code != ipc.CodeBadParam {
		t.Fatalf("error = %v, want a %s error", err, ipc.CodeBadParam)
	}
	return appErr.Message
}

func validStateRule() StateRuleInput {
	return StateRuleInput{Scope: StateRuleScopeGlobal, Region: staterule.RegionBottom, Pattern: "ok", State: "needs_me", Enabled: true}
}

// A rule's validation messages are whole sentences, and an import names the rule in front of them.
func TestStateRuleMessagesAreWholeSentences(t *testing.T) {
	long := validStateRule()
	long.Name = strings.Repeat("n", MaxStateRuleNameRunes+1)
	hostless := validStateRule()
	hostless.Scope = StateRuleScopeHost
	scoped := validStateRule()
	scoped.Scope = "bogus"
	pattern := validStateRule()
	pattern.Pattern = "(bad"

	for _, tc := range []struct {
		input StateRuleInput
		want  string
	}{
		{long, "Argument error: The rule name cannot exceed 128 characters"},
		{hostless, "Argument error: Rules scoped to hosts require a host to be selected"},
		{scoped, `Argument error: The rule scope is invalid: "bogus"`},
		{pattern, "Argument error: The rule's Match pattern is invalid: "},
	} {
		_, err := ValidateStateRuleInput(tc.input)
		if got := stateRuleMessage(t, err); !strings.HasPrefix(got, tc.want) || (tc.input.Pattern != "(bad" && got != tc.want) {
			t.Fatalf("validate message = %q, want %q", got, tc.want)
		}
	}

	ctx := context.Background()
	db := testStore(t)
	duplicate := validStateRule()
	duplicate.ID = ids.New()
	missingHost := validStateRule()
	missingHost.Scope, missingHost.AssetID = StateRuleScopeHost, ids.New()
	for _, tc := range []struct {
		inputs []StateRuleInput
		want   string
	}{
		{[]StateRuleInput{validStateRule(), long}, "Argument error: Rule #2: The rule name cannot exceed 128 characters"},
		{[]StateRuleInput{validStateRule(), scoped}, `Argument error: Rule #2: The rule scope is invalid: "bogus"`},
		{[]StateRuleInput{duplicate, duplicate}, "Argument error: Rule #2: ID is duplicated"},
		{[]StateRuleInput{{ID: "not an id"}}, "Argument error: Rule #1: ID has an invalid format"},
		{[]StateRuleInput{validStateRule(), missingHost}, "Argument error: Rule #2: The host of the rule does not exist or does not belong to the current user"},
	} {
		_, err := db.StateRuleImport(ctx, tc.inputs)
		if got := stateRuleMessage(t, err); got != tc.want {
			t.Fatalf("import message = %q, want %q", got, tc.want)
		}
	}
	_, err := db.StateRuleImport(ctx, []StateRuleInput{validStateRule(), pattern})
	if got := stateRuleMessage(t, err); !strings.HasPrefix(got, "Argument error: Rule #2: The rule's Match pattern is invalid: ") {
		t.Fatalf("import message = %q", got)
	}
}
