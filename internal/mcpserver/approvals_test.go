package mcpserver

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

type approvalWatcher struct {
	mu      sync.Mutex
	changes [][]Approval
	ready   chan Approval
}

func newApprovalWatcher() *approvalWatcher { return &approvalWatcher{ready: make(chan Approval, 8)} }

func (w *approvalWatcher) changed(_ string, pending []Approval) {
	w.mu.Lock()
	w.changes = append(w.changes, pending)
	w.mu.Unlock()
	if len(pending) > 0 {
		w.ready <- pending[len(pending)-1]
	}
}

func (w *approvalWatcher) last() []Approval {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.changes[len(w.changes)-1]
}

type askResult struct {
	answer ApprovalAnswer
	err    error
}

func ask(approvals *Approvals, ctx context.Context, approval Approval) chan askResult {
	done := make(chan askResult, 1)
	go func() {
		answer, err := approvals.Ask(ctx, approval)
		done <- askResult{answer: answer, err: err}
	}()
	return done
}

func TestApprovalsAnswerOnceAndCheckEnvironmentNames(t *testing.T) {
	watcher := newApprovalWatcher()
	approvals := NewApprovals(time.Hour, nil, watcher.changed)
	done := ask(approvals, context.Background(), Approval{TokenName: "claude", Tool: "send_keys", RequiredEnvironmentNames: []string{"production"}})
	pending := <-watcher.ready
	if pending.ID == "" || pending.TokenName != "claude" || pending.ExpiresAt <= pending.CreatedAt {
		t.Fatalf("pending = %+v", pending)
	}
	if err := approvals.Answer("", pending.ID, ApprovalAnswer{Allow: true}); !errors.Is(err, ErrApprovalNames) {
		t.Fatalf("allow without the names = %v", err)
	}
	if err := approvals.Answer("", pending.ID, ApprovalAnswer{Allow: true, EnvironmentNames: []string{"staging"}}); !errors.Is(err, ErrApprovalNames) {
		t.Fatalf("allow with wrong names = %v", err)
	}
	if err := approvals.Answer("", pending.ID, ApprovalAnswer{Allow: true, EnvironmentNames: []string{"production"}}); err != nil {
		t.Fatal(err)
	}
	result := <-done
	if result.err != nil || !result.answer.Allow {
		t.Fatalf("ask = %+v", result)
	}
	if err := approvals.Answer("", pending.ID, ApprovalAnswer{}); !errors.Is(err, ErrApprovalNotFound) {
		t.Fatalf("second answer = %v", err)
	}
	if len(approvals.List("")) != 0 || len(watcher.last()) != 0 {
		t.Fatalf("approvals left: %+v", approvals.List(""))
	}
}

func TestApprovalsDenyNeedsNoNames(t *testing.T) {
	watcher := newApprovalWatcher()
	approvals := NewApprovals(time.Hour, nil, watcher.changed)
	done := ask(approvals, context.Background(), Approval{Tool: "send_keys", RequiredEnvironmentNames: []string{"production"}})
	pending := <-watcher.ready
	if err := approvals.Answer("", pending.ID, ApprovalAnswer{Allow: false}); err != nil {
		t.Fatal(err)
	}
	if result := <-done; result.err != nil || result.answer.Allow {
		t.Fatalf("ask = %+v", result)
	}
}

func TestApprovalsEndWithoutAnAnswer(t *testing.T) {
	t.Run("client gone", func(t *testing.T) {
		watcher := newApprovalWatcher()
		approvals := NewApprovals(time.Hour, nil, watcher.changed)
		ctx, cancel := context.WithCancel(context.Background())
		done := ask(approvals, ctx, Approval{Tool: "send_keys"})
		<-watcher.ready
		cancel()
		if result := <-done; !errors.Is(result.err, context.Canceled) {
			t.Fatalf("ask = %+v", result)
		}
		if len(approvals.List("")) != 0 || len(watcher.last()) != 0 {
			t.Fatal("the abandoned approval is still listed")
		}
	})
	t.Run("expired", func(t *testing.T) {
		approvals := NewApprovals(10*time.Millisecond, nil, nil)
		if _, err := approvals.Ask(context.Background(), Approval{Tool: "send_keys"}); !IsApprovalRefusal(err) {
			t.Fatalf("expired ask = %v", err)
		}
	})
	t.Run("server stopped", func(t *testing.T) {
		watcher := newApprovalWatcher()
		approvals := NewApprovals(time.Hour, nil, watcher.changed)
		done := ask(approvals, context.Background(), Approval{Tool: "send_keys"})
		<-watcher.ready
		approvals.Stop()
		if result := <-done; !IsApprovalRefusal(result.err) {
			t.Fatalf("ask = %+v", result)
		}
		// Later requests wait again.
		again := ask(approvals, context.Background(), Approval{Tool: "send_keys"})
		pending := <-watcher.ready
		if err := approvals.Answer("", pending.ID, ApprovalAnswer{Allow: true}); err != nil {
			t.Fatal(err)
		}
		if result := <-again; result.err != nil || !result.answer.Allow {
			t.Fatalf("ask after stop = %+v", result)
		}
	})
}

func TestApprovalsCapPendingPerTokenAndRefuseByToken(t *testing.T) {
	approvals := NewApprovals(time.Minute, nil, nil)
	ended := make(chan error, MaxPendingPerToken+2)
	for range MaxPendingPerToken {
		go func() {
			_, err := approvals.Ask(context.Background(), Approval{TokenID: "a"})
			ended <- err
		}()
	}
	go func() {
		_, err := approvals.Ask(context.Background(), Approval{TokenID: "b"})
		ended <- err
	}()
	deadline := time.Now().Add(5 * time.Second)
	for len(approvals.List("")) < MaxPendingPerToken+1 {
		if time.Now().After(deadline) {
			t.Fatalf("pending = %d", len(approvals.List("")))
		}
		time.Sleep(time.Millisecond)
	}
	if _, err := approvals.Ask(context.Background(), Approval{TokenID: "a"}); !errors.Is(err, errApprovalTooMany) {
		t.Fatalf("over the limit = %v", err)
	}
	approvals.RefuseToken("a")
	for range MaxPendingPerToken {
		if err := <-ended; !errors.Is(err, errApprovalRevoked) || !IsApprovalRefusal(err) {
			t.Fatalf("refused = %v", err)
		}
	}
	if pending := approvals.List(""); len(pending) != 1 || pending[0].TokenID != "b" {
		t.Fatalf("pending = %+v", pending)
	}
	approvals.Stop()
	if err := <-ended; !errors.Is(err, errApprovalStopped) {
		t.Fatalf("stopped = %v", err)
	}
}

func TestApprovalsBelongToTheirOwner(t *testing.T) {
	type change struct {
		owner   string
		pending []Approval
	}
	changes := make(chan change, 16)
	approvals := NewApprovals(time.Hour, nil, func(owner string, pending []Approval) { changes <- change{owner, pending} })
	done := ask(approvals, context.Background(), Approval{OwnerID: "alice", TokenID: "a", Tool: "send_keys"})
	first := <-changes
	if first.owner != "alice" || len(first.pending) != 1 {
		t.Fatalf("change = %+v", first)
	}
	id := first.pending[0].ID
	if pending := approvals.List("bob"); len(pending) != 0 {
		t.Fatalf("bob sees %+v", pending)
	}
	if err := approvals.Answer("bob", id, ApprovalAnswer{Allow: true}); !errors.Is(err, ErrApprovalNotFound) {
		t.Fatalf("bob answered alice's approval: %v", err)
	}
	if err := approvals.Answer("", id, ApprovalAnswer{Allow: true}); !errors.Is(err, ErrApprovalNotFound) {
		t.Fatalf("an ownerless caller answered alice's approval: %v", err)
	}
	if err := approvals.Answer("alice", id, ApprovalAnswer{Allow: true}); err != nil {
		t.Fatal(err)
	}
	if result := <-done; result.err != nil || !result.answer.Allow {
		t.Fatalf("result = %+v", result)
	}
	if drained := <-changes; drained.owner != "alice" || len(drained.pending) != 0 {
		t.Fatalf("drained change = %+v", drained)
	}
}

func TestApprovalsRefuseAnOwner(t *testing.T) {
	approvals := NewApprovals(time.Hour, nil, nil)
	alice := ask(approvals, context.Background(), Approval{OwnerID: "alice", TokenID: "a"})
	bob := ask(approvals, context.Background(), Approval{OwnerID: "bob", TokenID: "b"})
	for len(approvals.List("alice")) == 0 || len(approvals.List("bob")) == 0 {
		time.Sleep(time.Millisecond)
	}
	approvals.RefuseOwner("alice")
	if result := <-alice; !IsApprovalRefusal(result.err) {
		t.Fatalf("alice = %+v", result)
	}
	if pending := approvals.List("bob"); len(pending) != 1 {
		t.Fatalf("bob's approval went too: %+v", pending)
	}
	approvals.Stop()
	<-bob
}

func TestApprovalsSayWhenNoSessionWasOpen(t *testing.T) {
	for _, present := range []bool{false, true} {
		approvals := NewApprovals(10*time.Millisecond, nil, nil)
		approvals.SetPresence(func(owner string) bool { return present && owner == "alice" })
		_, err := approvals.Ask(context.Background(), Approval{OwnerID: "alice", TokenID: "a"})
		if !IsApprovalRefusal(err) || errors.Is(err, errApprovalAbsent) == present {
			t.Fatalf("present %v: err = %v", present, err)
		}
	}
}

func TestApprovalsBoundWhatOneAccountWaitsFor(t *testing.T) {
	approvals := NewApprovals(time.Minute, nil, nil)
	ended := make(chan error, MaxPendingPerOwner+1)
	// Two tokens of one account each stay under their own limit.
	for i := range MaxPendingPerOwner {
		token := "a1"
		if i%2 == 1 {
			token = "a2"
		}
		go func() {
			_, err := approvals.Ask(context.Background(), Approval{OwnerID: "alice", TokenID: token})
			ended <- err
		}()
	}
	go func() {
		_, err := approvals.Ask(context.Background(), Approval{OwnerID: "bob", TokenID: "b1"})
		ended <- err
	}()
	deadline := time.Now().Add(5 * time.Second)
	for len(approvals.List("alice")) < MaxPendingPerOwner || len(approvals.List("bob")) < 1 {
		if time.Now().After(deadline) {
			t.Fatalf("pending = %d, %d", len(approvals.List("alice")), len(approvals.List("bob")))
		}
		time.Sleep(time.Millisecond)
	}
	if _, err := approvals.Ask(context.Background(), Approval{OwnerID: "alice", TokenID: "a3"}); !errors.Is(err, errApprovalTooMany) {
		t.Fatalf("a third token over the account's limit = %v", err)
	}
	approvals.Stop()
	for range MaxPendingPerOwner + 1 {
		if err := <-ended; !errors.Is(err, errApprovalStopped) {
			t.Fatalf("stopped = %v", err)
		}
	}
}
