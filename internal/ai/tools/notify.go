package tools

import (
	"context"
	"github.com/Hello-CTF/NexTerm/internal/msg"
	"strings"
	"unicode/utf8"
)

const (
	NotifyTool       = "notify"
	notifyMessageMax = 200
)

type NotifyArgs struct {
	Message string `json:"message" jsonschema:"required" jsonschema_description:"Notification text (at most 200 characters)"`
}

type notifyOwnerContextKey struct{}

func WithNotifyOwner(ctx context.Context, ownerID string) context.Context {
	return context.WithValue(ctx, notifyOwnerContextKey{}, ownerID)
}

func NotifyOwnerID(ctx context.Context) string {
	ownerID, _ := ctx.Value(notifyOwnerContextKey{}).(string)
	return ownerID
}

func (r *Registry) notify(ctx context.Context, raw []byte) Output {
	if r.deps.Notify == nil {
		return Fail(msg.New("The notification service is not configured"))
	}
	var args NotifyArgs
	if err := decode(raw, &args); err != nil {
		return Fail(err)
	}
	message := strings.TrimSpace(args.Message)
	if message == "" {
		return Fail(invalid("%s", msg.T("message cannot be empty")))
	}
	if !utf8.ValidString(message) || len([]rune(message)) > notifyMessageMax {
		return Fail(invalid(msg.T("The notification content is too long or is not valid UTF-8 (limit: %d characters)"), notifyMessageMax))
	}
	if err := r.deps.Notify(ctx, message); err != nil {
		return Fail(err)
	}
	return OK(msg.T("The in-app notification was delivered; also include the notification content in this turn's reply, because the popup may be missed"))
}
