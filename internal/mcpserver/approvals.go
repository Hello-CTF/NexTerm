package mcpserver

import (
	"context"
	"errors"
	"slices"
	"sync"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/ai/guard"
	"github.com/Hello-CTF/NexTerm/internal/ids"
	"github.com/Hello-CTF/NexTerm/internal/msg"
)

// ApprovalTTL is how long a client's request waits for the user before it is refused.
const ApprovalTTL = 5 * time.Minute

// MaxPendingPerToken bounds the confirmations one token's calls may wait for at the same time; MaxPendingPerOwner
// bounds those of all of one account's tokens on the browser-mode server.
const (
	MaxPendingPerToken = 4
	MaxPendingPerOwner = 8
)

// Approval is one tool call of an external client waiting for the user's confirmation in the app.
type Approval struct {
	ID string `json:"id"`
	// OwnerID is the account whose token's call waits; only that account sees and answers it. Empty on the desktop.
	OwnerID string `json:"-"`
	// TokenID is the token whose call waits; revoking it refuses the call.
	TokenID    string `json:"tokenId"`
	TokenName  string `json:"tokenName"`
	ClientName string `json:"clientName,omitempty"`
	Tool       string `json:"tool"`
	Risk       string `json:"risk"`
	Rendered   string `json:"rendered"`
	Reason     string `json:"reason,omitempty"`
	Detail     string `json:"detail,omitempty"`
	// Commands is the full command list of a command call, shown in full.
	Commands []string `json:"commands,omitempty"`
	// PreviewTitle names what a write changes; PreviewBefore and PreviewAfter are its content before and after, empty
	// before for something new.
	PreviewTitle  string `json:"previewTitle,omitempty"`
	PreviewBefore string `json:"previewBefore,omitempty"`
	PreviewAfter  string `json:"previewAfter,omitempty"`
	// RequiredEnvironmentNames are the production environment names the user must type back to allow the call.
	RequiredEnvironmentNames []string `json:"requiredEnvironmentNames,omitempty"`
	CreatedAt                int64    `json:"createdAt"`
	ExpiresAt                int64    `json:"expiresAt"`
}

// ApprovalAnswer is the user's decision on one approval.
type ApprovalAnswer struct {
	Allow            bool
	EnvironmentNames []string
}

var (
	ErrApprovalNotFound = msg.New("The request no longer waits for confirmation")
	ErrApprovalNames    = msg.New("The typed environment names do not match; the operation was not allowed")
	errApprovalExpired  = msg.New("The user did not confirm the operation in time; it was not run")
	errApprovalAbsent   = msg.New("No NexTerm browser session of the token's owner was open to confirm the operation in time; it was not run")
	errApprovalStopped  = msg.New("The MCP server stopped before the user confirmed the operation; it was not run")
	errApprovalRevoked  = msg.New("The token was revoked before the user confirmed the operation; it was not run")
	errApprovalTooMany  = msg.New("Too many operations of this client are waiting for confirmation; this one was not run")
)

type pendingApproval struct {
	approval Approval
	answer   chan ApprovalAnswer
	// revoked closes when the approval's token is revoked.
	revoked chan struct{}
}

// Approvals holds the confirmations external clients wait for. Each one is answered once, by the user in the app.
type Approvals struct {
	ttl     time.Duration
	now     func() time.Time
	changed func(ownerID string, pending []Approval)
	// present (optional) reports whether an owner has an open app session to answer in; a request that times out
	// while none is open says so.
	present func(ownerID string) bool

	// notifyMu keeps the change notifications in the order of the changes.
	notifyMu sync.Mutex
	mu       sync.Mutex
	pending  map[string]*pendingApproval
	stopped  chan struct{}
}

// NewApprovals returns an empty set; changed (optional) receives an owner's pending list after every change to it.
func NewApprovals(ttl time.Duration, now func() time.Time, changed func(ownerID string, pending []Approval)) *Approvals {
	if ttl <= 0 {
		ttl = ApprovalTTL
	}
	if now == nil {
		now = time.Now
	}
	return &Approvals{ttl: ttl, now: now, changed: changed, pending: map[string]*pendingApproval{}, stopped: make(chan struct{})}
}

// SetPresence sets how the set tells whether an owner has an app session open; set it before the first request.
func (a *Approvals) SetPresence(present func(ownerID string) bool) {
	a.mu.Lock()
	a.present = present
	a.mu.Unlock()
}

// Ask shows the approval and waits for the user's answer. A request that times out, whose client goes away, or
// that the server drops on stop is refused with an error.
func (a *Approvals) Ask(ctx context.Context, approval Approval) (ApprovalAnswer, error) {
	now := a.now()
	approval.ID = ids.New()
	approval.CreatedAt = now.UnixMilli()
	approval.ExpiresAt = now.Add(a.ttl).UnixMilli()
	entry := &pendingApproval{approval: approval, answer: make(chan ApprovalAnswer, 1), revoked: make(chan struct{})}
	var stopped chan struct{}
	full := false
	a.change(func() []string {
		waiting, owned := 0, 0
		for _, other := range a.pending {
			if other.approval.TokenID == approval.TokenID {
				waiting++
			}
			if approval.OwnerID != "" && other.approval.OwnerID == approval.OwnerID {
				owned++
			}
		}
		if waiting >= MaxPendingPerToken || owned >= MaxPendingPerOwner {
			full = true
			return nil
		}
		stopped = a.stopped
		a.pending[approval.ID] = entry
		return []string{approval.OwnerID}
	})
	if full {
		return ApprovalAnswer{}, errApprovalTooMany
	}
	timer := time.NewTimer(a.ttl)
	defer timer.Stop()
	var err error
	select {
	case answer := <-entry.answer:
		return answer, nil
	case <-ctx.Done():
		err = ctx.Err()
	case <-timer.C:
		err = errApprovalExpired
		a.mu.Lock()
		present := a.present
		a.mu.Unlock()
		if present != nil && !present(approval.OwnerID) {
			err = errApprovalAbsent
		}
	case <-stopped:
		err = errApprovalStopped
	case <-entry.revoked:
		err = errApprovalRevoked
	}
	waiting := false
	a.change(func() []string {
		_, waiting = a.pending[approval.ID]
		delete(a.pending, approval.ID)
		if !waiting {
			return nil
		}
		return []string{approval.OwnerID}
	})
	if !waiting {
		// The answer arrived while the wait ended; it was taken out together with the entry.
		select {
		case answer := <-entry.answer:
			return answer, nil
		default:
		}
	}
	return ApprovalAnswer{}, err
}

// Answer records the user's decision on an approval of the owner; another owner's approval is not found. Allowing a
// production target needs the environment names typed back exactly.
func (a *Approvals) Answer(ownerID, id string, answer ApprovalAnswer) error {
	var err error
	a.change(func() []string {
		entry := a.pending[id]
		if entry == nil || entry.approval.OwnerID != ownerID {
			err = ErrApprovalNotFound
			return nil
		}
		if answer.Allow && !guard.EnvironmentNamesMatch(answer.EnvironmentNames, entry.approval.RequiredEnvironmentNames) {
			err = ErrApprovalNames
			return nil
		}
		delete(a.pending, id)
		entry.answer <- answer
		return []string{ownerID}
	})
	return err
}

// List returns the approvals of an owner waiting for the user, oldest first.
func (a *Approvals) List(ownerID string) []Approval {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.listLocked(ownerID)
}

// Stop refuses every waiting approval; later requests wait again.
func (a *Approvals) Stop() {
	a.mu.Lock()
	close(a.stopped)
	a.stopped = make(chan struct{})
	a.mu.Unlock()
}

// RefuseToken refuses every approval a token's calls wait for.
func (a *Approvals) RefuseToken(tokenID string) {
	a.refuse(func(approval Approval) bool { return approval.TokenID == tokenID })
}

// RefuseOwner refuses every approval an owner's calls wait for, when the account may no longer use its tokens.
func (a *Approvals) RefuseOwner(ownerID string) {
	a.refuse(func(approval Approval) bool { return approval.OwnerID == ownerID })
}

func (a *Approvals) refuse(selected func(Approval) bool) {
	a.change(func() []string {
		var owners []string
		for id, entry := range a.pending {
			if selected(entry.approval) {
				delete(a.pending, id)
				close(entry.revoked)
				if !slices.Contains(owners, entry.approval.OwnerID) {
					owners = append(owners, entry.approval.OwnerID)
				}
			}
		}
		return owners
	})
}

func (a *Approvals) listLocked(ownerID string) []Approval {
	result := make([]Approval, 0, len(a.pending))
	for _, entry := range a.pending {
		if entry.approval.OwnerID == ownerID {
			result = append(result, entry.approval)
		}
	}
	slices.SortFunc(result, func(left, right Approval) int {
		if left.CreatedAt != right.CreatedAt {
			return int(left.CreatedAt - right.CreatedAt)
		}
		if left.ID < right.ID {
			return -1
		}
		return 1
	})
	return result
}

// change applies one mutation and notifies the new pending list of every owner it reports changed. Notifications run
// outside the state lock but in the order of the changes.
func (a *Approvals) change(mutate func() []string) {
	a.notifyMu.Lock()
	defer a.notifyMu.Unlock()
	a.mu.Lock()
	owners := mutate()
	snapshots := make([][]Approval, len(owners))
	for index, owner := range owners {
		snapshots[index] = a.listLocked(owner)
	}
	a.mu.Unlock()
	if a.changed == nil {
		return
	}
	for index, owner := range owners {
		a.changed(owner, snapshots[index])
	}
}

// IsApprovalRefusal reports whether err ended a call because nobody allowed it in time.
func IsApprovalRefusal(err error) bool {
	return errors.Is(err, errApprovalExpired) || errors.Is(err, errApprovalAbsent) || errors.Is(err, errApprovalStopped) || errors.Is(err, errApprovalRevoked) || errors.Is(err, errApprovalTooMany)
}
