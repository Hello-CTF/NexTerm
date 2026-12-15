package mount

import (
	"context"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/msg"
	"github.com/Hello-CTF/NexTerm/internal/store"
)

var MacOSUnavailableReason = msg.T("Disk mounts are not supported on macOS yet")

type Entry struct {
	ID         string  `json:"id"`
	LocalPoint string  `json:"localPoint"`
	Remote     string  `json:"remote"`
	SessionID  *string `json:"sessionId"`
	CreatedAt  *int64  `json:"createdAt"`
	Managed    bool    `json:"managed"`
}

type CreateArgs struct {
	SessionID  string `json:"sessionId"`
	RemotePath string `json:"remotePath"`
	LocalPoint string `json:"localPoint"`
	Username   string `json:"username,omitempty"`
	Password   string `json:"password,omitempty"`
}

type RemoveArgs struct {
	LocalPoint string `json:"localPoint"`
	SessionID  string `json:"sessionId,omitempty"`
}

type Auditor interface {
	AuditInsert(context.Context, store.AuditInput) error
}

type Config struct {
	Auditor        Auditor
	SessionHost    func(context.Context, string) (string, error)
	CommandTimeout time.Duration
	NewID          func() string
	Now            func() time.Time
	OnError        func(error)
	// MultiUser disables mounting for account-based servers, where sshfs would run with the service
	// process's SSH configuration and credentials.
	MultiUser bool
}
