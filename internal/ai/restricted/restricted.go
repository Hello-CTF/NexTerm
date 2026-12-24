// Package restricted names the settings that keep a server account strict after its readable data was deleted. The
// deletion takes the user's own AI settings along. Where one of them was stricter than the default, a mark without any
// content stays, and the account starts with the strict value until it has a setting of its own again.
//
// A mark is no setting of the user: nothing collects it for sync, and it counts only while the real setting is missing.
// Two parts of a Permission mark count on beside a setting from an app: lost rules until block rules arrive, and the lost
// mode of a stricter host for good. Saving the AI permissions on the server ends every one, with one exception: read-only
// is what the interface shows while a host mode is lost, so saving with it ends only the lost rules.
package restricted

import (
	"context"

	"github.com/Hello-CTF/NexTerm/internal/ipc"
)

type Area string

const (
	// Permission: the assistant only reads.
	Permission Area = "permission"
	// Privacy: the privacy filter is on without a model, which refuses requests.
	Privacy Area = "privacy"
	// Memory: AI memory is neither used nor offered as a tool.
	Memory Area = "memory"
)

// Mark is the value of a mark. Permission has stricter ones:
//   - RulesLost: the user had block rules, which stopped reading too, so read-only alone would allow more than before.
//   - HostLost: a host had a stricter mode of its own. Apps do not send which one, so all hosts stay read-only, whatever
//     general setting arrives.
//
// A value that this version does not know is as strict as both, so only the presence of a mark counts elsewhere.
const (
	Mark             = "1"
	RulesLost        = "2"
	HostLost         = "3"
	RulesAndHostLost = "4"
)

// Parts returns what a Permission mark says beyond Mark, and whether this version knows it.
func Parts(mark string) (rules, host, known bool) {
	switch mark {
	case Mark:
		return false, false, true
	case RulesLost:
		return true, false, true
	case HostLost:
		return false, true, true
	}
	return true, true, mark == RulesAndHostLost
}

// Of returns the Permission mark with these parts.
func Of(rules, host bool) string {
	switch {
	case rules && host:
		return RulesAndHostLost
	case rules:
		return RulesLost
	case host:
		return HostLost
	}
	return Mark
}

// Key returns the setting that holds the mark of an account.
func Key(area Area, userID string) string {
	return "ai.restricted." + string(area) + ".user." + userID
}

type settings interface {
	SettingGet(context.Context, string) (string, bool, error)
}

// In returns the mark of the account of ctx. Without an account there is none.
func In(ctx context.Context, from settings, area Area) (string, bool, error) {
	userID, _ := ipc.UserIDFromContext(ctx)
	return For(ctx, from, area, userID)
}

// For is In for an account that is known by its id.
func For(ctx context.Context, from settings, area Area, userID string) (string, bool, error) {
	if userID == "" {
		return "", false, nil
	}
	return from.SettingGet(ctx, Key(area, userID))
}
