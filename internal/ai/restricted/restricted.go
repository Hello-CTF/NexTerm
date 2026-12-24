// Package restricted names the settings that keep a server account strict after its readable data was deleted. The
// deletion takes the user's own AI settings along. Where one of them was stricter than the default, a mark without any
// content stays, and the account starts with the strict value until it has a setting of its own again.
//
// A mark is no setting of the user: nothing collects it for sync, and it counts only while the real setting is missing.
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

// Mark is the value of a mark that is set.
const Mark = "1"

// Key returns the setting that holds the mark of an account.
func Key(area Area, userID string) string {
	return "ai.restricted." + string(area) + ".user." + userID
}

type settings interface {
	SettingGet(context.Context, string) (string, bool, error)
}

// In reports whether the account of ctx has the mark. Without an account there is none.
func In(ctx context.Context, from settings, area Area) (bool, error) {
	userID, ok := ipc.UserIDFromContext(ctx)
	if !ok || userID == "" {
		return false, nil
	}
	return For(ctx, from, area, userID)
}

// For is In for an account that is known by its id.
func For(ctx context.Context, from settings, area Area, userID string) (bool, error) {
	if userID == "" {
		return false, nil
	}
	value, found, err := from.SettingGet(ctx, Key(area, userID))
	return found && value == Mark, err
}
