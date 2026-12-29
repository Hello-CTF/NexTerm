package ipc

import (
	"context"
	"errors"
)

type Topic string

const (
	TopicSessionStatus     Topic = "session://status"
	TopicConnectProgress   Topic = "session://connect-progress"
	TopicHelperProgress    Topic = "session://helper-progress"
	TopicTerminalExit      Topic = "terminal://exit"
	TopicTerminalThrottled Topic = "terminal://throttled"
	TopicTerminalControl   Topic = "terminal://control"
	// TopicTerminalAttention carries a tab's attention state after each change.
	TopicTerminalAttention Topic = "terminal://attention"
	// TopicTerminalInputSource reports that the AI typed into a tab.
	TopicTerminalInputSource Topic = "terminal://input-source"
	TopicFSProgress          Topic = "fs://progress"
	// TopicFSChanged reports changes inside directories the file manager watches.
	TopicFSChanged Topic = "fs://changed"
	// TopicFSWatch reports how a session's watched directories are followed.
	TopicFSWatch         Topic = "fs://watch"
	TopicDockerStats     Topic = "docker://stats"
	TopicAIEvent         Topic = "ai://event"
	TopicSyncStatus      Topic = "sync://status"
	TopicAppError        Topic = "app://error"
	TopicLayoutChanged   Topic = "layout://changed"
	TopicDeviceStatus    Topic = "device://status"
	TopicUpdateProgress  Topic = "update://progress"
	TopicAINotification  Topic = "ai://notification"
	TopicAIWatchToolData Topic = "ai://watch-tool-data"
	// TopicAIConversationRun reports a scheduled or event-triggered run that
	// started, ended or was skipped in a conversation, so an open panel shows
	// a run it did not start.
	TopicAIConversationRun Topic = "ai://conversation-run"
	TopicInventoryChanged  Topic = "inventory://changed"
	// TopicLocalHelperStatus carries the local helper status after each change.
	TopicLocalHelperStatus Topic = "local://helper-status"
	// TopicTerminalSessions carries one host's durable sessions after a
	// cross-host listing refreshed it.
	TopicTerminalSessions Topic = "terminal://sessions"
	// TopicDevicePath carries a device's connection path status (relay or direct and why) after each change.
	TopicDevicePath Topic = "fleet://device-path"
	// TopicMCPApprovals carries the MCP client calls waiting for the user's confirmation after each change.
	TopicMCPApprovals Topic = "mcp://approvals"
	// TopicKubeSignIn carries what a cluster's credential plugin prints while it waits for the user to sign in.
	TopicKubeSignIn Topic = "kube://sign-in"
	// TopicPreferencesChanged notifies the account's open browser tabs that its preferences changed.
	TopicPreferencesChanged Topic = "preferences://changed"
)

var ErrEventsUnavailable = errors.New("event adapter is not configured")

type LayoutChangedEvent struct {
	Revision int64 `json:"revision"`
}

type InventoryChangedEvent struct {
	Source  string `json:"source"`
	GroupID string `json:"groupId"`
}

// AIConversationRunEvent describes an unattended run in a conversation; the
// server delivers it only to OwnerID. Phase is "started", "finished" or
// "skipped"; At is unix milliseconds.
type AIConversationRunEvent struct {
	OwnerID        string `json:"ownerId"`
	ConversationID string `json:"conversationId"`
	Name           string `json:"name,omitempty"`
	Source         string `json:"source,omitempty"`
	Phase          string `json:"phase"`
	At             int64  `json:"at"`
}

// AINotificationEvent is an in-app notification emitted by the AI notify tool; OwnerID is the session owner,
// the server filters by subscriber identity (empty owner is not delivered), and the desktop delivers locally when it has no identity.
type AINotificationEvent struct {
	OwnerID string `json:"ownerId"`
	Text    string `json:"text"`
}

// SyncStatusEvent carries the owning account for server delivery. An empty OwnerID remains a desktop-local
// notification, but authenticated server subscriptions reject it.
type SyncStatusEvent struct {
	OwnerID string `json:"ownerId,omitempty"`
	// Applied marks a status event that follows remote changes landing locally; plain status changes leave it unset.
	Applied bool `json:"applied,omitempty"`
}

// PreferencesChangedEvent notifies the owning account's open browser tabs that one or more
// preferences changed, so they refresh immediately instead of waiting for a sync poll.
type PreferencesChangedEvent struct {
	OwnerID string   `json:"-"`
	Keys    []string `json:"keys,omitempty"`
}

type AppErrorEvent struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

type ConnectProgressEvent struct {
	AssetID string `json:"assetId"`
	Stage   string `json:"stage"`
	Hop     int    `json:"hop"`
	Hops    int    `json:"hops"`
	Host    string `json:"host"`
	Port    int    `json:"port"`
}

type HelperProgressEvent struct {
	SessionID   string `json:"sessionId"`
	AssetID     string `json:"assetId"`
	OperationID string `json:"operationId,omitempty"`
	Attempt     int    `json:"attempt,omitempty"`
	Attempts    int    `json:"attempts,omitempty"`
	Deadline    int64  `json:"deadline,omitempty"`
	Step        int    `json:"step"`
	Steps       int    `json:"steps"`
	Stage       string `json:"stage"`
	Cause       string `json:"cause,omitempty"`
	Path        string `json:"path,omitempty"`
	Transport   string `json:"transport,omitempty"`
	Transferred int64  `json:"transferred"`
	Total       int64  `json:"total"`
	Percent     int    `json:"percent"`
	Done        bool   `json:"done"`
	Error       string `json:"error,omitempty"`
}

// KubeSignInEvent is the error output of a kubeconfig exec plugin that is still running, such as a device code, for
// the clusters it signs in to. Done reports that it ended. Only the desktop app runs plugins; the server does not
// deliver this event.
type KubeSignInEvent struct {
	AssetIDs []string `json:"assetIds"`
	Command  string   `json:"command"`
	Output   string   `json:"output,omitempty"`
	Done     bool     `json:"done,omitempty"`
}

// DeviceStatusEvent is the device control channel's online/offline notification; it carries only the device ID and online state,
// the device list itself is still filtered by /fleet/devices along the owner/admin boundary.
type DeviceStatusEvent struct {
	DeviceID string `json:"deviceId"`
	Online   bool   `json:"online"`
}

type Event struct {
	Event   Topic  `json:"event"`
	Payload any    `json:"payload"`
	OwnerID string `json:"-"`
}

type eventOwnerContextKey struct{}

func WithEventOwner(ctx context.Context, ownerID string) context.Context {
	return context.WithValue(ctx, eventOwnerContextKey{}, ownerID)
}

func EventOwnerID(ctx context.Context) string {
	ownerID, _ := ctx.Value(eventOwnerContextKey{}).(string)
	return ownerID
}

type Emitter interface {
	Emit(context.Context, Event) error
}

type EmitterFunc func(context.Context, Event) error

func (f EmitterFunc) Emit(ctx context.Context, event Event) error {
	return f(ctx, event)
}

func Emit[T any](ctx context.Context, emitter Emitter, topic Topic, payload T) error {
	if emitter == nil {
		return ErrEventsUnavailable
	}
	event := Event{Event: topic, Payload: payload, OwnerID: EventOwnerID(ctx)}
	return emitter.Emit(ctx, event)
}
