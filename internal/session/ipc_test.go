package session

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/Hello-CTF/NexTerm/internal/durable"
	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/supervisor"
	"github.com/Hello-CTF/NexTerm/internal/transport/ssh"
)

func TestAdaptEmitterPreservesSharedTopicAndPayload(t *testing.T) {
	var captured ipc.Event
	emitter := AdaptEmitter(ipc.EmitterFunc(func(_ context.Context, event ipc.Event) error {
		captured = event
		return nil
	}))
	payload := StatusEvent{SessionID: "s1", Status: StatusConnected}
	if err := emitter.EmitSessionEvent(context.Background(), Event{Topic: TopicSessionStatus, Payload: payload}); err != nil {
		t.Fatal(err)
	}
	if captured.Event != ipc.TopicSessionStatus {
		t.Fatalf("topic = %q", captured.Event)
	}
	if got, ok := captured.Payload.(StatusEvent); !ok || got != payload {
		t.Fatalf("payload = %#v", captured.Payload)
	}
}

func TestIPCErrorPreservesControlAndLifecycleCodes(t *testing.T) {
	tests := []struct {
		err  error
		code ipc.Code
	}{
		{err: ErrSessionNotFound, code: ipc.CodeNotFound},
		{err: ErrTabNotFound, code: ipc.CodeNotFound},
		{err: durable.ErrNotFound, code: ipc.CodeNotFound},
		{err: ErrDisconnected, code: ipc.CodeDisconnected},
		{err: ErrUnsupported, code: ipc.CodeUnsupported},
		{err: ErrDurableDisabled, code: ipc.CodeUnsupported},
		{err: ErrAmbiguousDurable, code: ipc.CodeBadParam},
		{err: durable.ErrUnavailable, code: ipc.CodeDisconnected},
		{err: fmt.Errorf("%w: dial supervisor: connection refused", durable.ErrUnavailable), code: ipc.CodeDisconnected},
		{err: ErrInvalidSize, code: ipc.CodeBadParam},
		{err: ErrHidden, code: ipc.CodeBadParam},
		{err: durable.ErrInvalidInput, code: ipc.CodeBadParam},
		{err: durable.ErrAlreadyExists, code: ipc.CodeBadParam},
		{err: context.DeadlineExceeded, code: ipc.CodeTimeout},
		{err: errors.New("other"), code: ipc.CodeInternal},
	}
	for _, test := range tests {
		if got := IPCError(test.err).Code; got != test.code {
			t.Errorf("IPCError(%v) code = %s, want %s", test.err, got, test.code)
		}
	}
}

func TestIPCErrorUserMessagesAreActionable(t *testing.T) {
	tests := []struct {
		err  error
		code ipc.Code
		want string
	}{
		{err: ErrSessionNotFound, code: ipc.CodeNotFound, want: "The session does not exist or has been closed"},
		{err: fmt.Errorf("lookup: %w", ErrSessionNotFound), code: ipc.CodeNotFound, want: "The session does not exist or has been closed"},
		{err: ErrTabNotFound, code: ipc.CodeNotFound, want: "The terminal tab does not exist or has been closed"},
		{err: ErrDisconnected, code: ipc.CodeDisconnected, want: "The session is disconnected; reconnect"},
		{err: ErrSessionClosed, code: ipc.CodeDisconnected, want: "The session is closed"},
		{err: ErrTabClosed, code: ipc.CodeDisconnected, want: "The terminal tab has been closed"},
		{err: ErrUnsupported, code: ipc.CodeUnsupported, want: "does not support this operation"},
		{err: durable.ErrUnavailable, code: ipc.CodeDisconnected, want: "the host connection may have been lost"},
		{err: fmt.Errorf("%w: dial supervisor: connection refused", durable.ErrUnavailable), code: ipc.CodeDisconnected, want: "connection refused"},
		{err: ErrDurableDisabled, code: ipc.CodeUnsupported, want: "Existing persistent terminals can be restored from background sessions"},
		{err: ErrAmbiguousDurable, code: ipc.CodeBadParam, want: "specify a session"},
		{err: ErrTabOpenElsewhere, code: ipc.Code("tab_open_elsewhere"), want: "already open in another workspace"},
		{err: ErrDurableUnrecoverable, code: ipc.Code("durable_unrecoverable"), want: "cannot be restored"},
		{err: fmt.Errorf("%w: %w", durable.ErrUnavailable, supervisor.ErrHelperUpgradeRequired), code: ipc.Code("helper_upgrade_required"), want: "upgrade it to use persistent terminals"},
		{err: durable.ErrGenerationMismatch, code: ipc.Code("durable_helper_restarted"), want: "persistent terminal component on the host restarted"},
		{err: supervisor.ErrClientUpgradeRequired, code: ipc.Code("client_upgrade_required"), want: "upgrade the client"},
		{err: ErrInvalidSize, code: ipc.CodeBadParam, want: "The terminal size is invalid"},
		{err: context.DeadlineExceeded, code: ipc.CodeTimeout, want: "The operation timed out"},
		{err: fmt.Errorf("reconnect: %w", ErrAssetSessionConflict), code: ipc.CodeInternal, want: "This asset already has an active session"},
	}
	for _, test := range tests {
		got := IPCError(test.err)
		if got.Code != test.code {
			t.Errorf("IPCError(%v) code = %s, want %s", test.err, got.Code, test.code)
		}
		if !strings.Contains(got.Message, test.want) {
			t.Errorf("IPCError(%v) message = %q, want it to contain %q", test.err, got.Message, test.want)
		}
	}
}

func TestIPCErrorHostKeyMessageIsActionable(t *testing.T) {
	keyErr := &ssh.HostKeyError{Pending: true, Presented: ssh.HostKey{Host: "203.0.113.10", Port: 2222, KeyType: "ssh-ed25519", Fingerprint: "SHA256:abc"}}
	got := IPCError(keyErr)
	if got.Code != ipc.CodeHostKeyPending {
		t.Fatalf("code = %s, want host_key_pending", got.Code)
	}
	if !strings.Contains(got.Message, "has not been confirmed") || strings.Contains(got.Message, "SHA256") {
		t.Fatalf("message = %q, want an actionable hint without the raw fingerprint", got.Message)
	}
	if detail, ok := got.Detail.(hostKeyDetail); !ok || detail.Fingerprint != "SHA256:abc" {
		t.Fatalf("detail = %#v, want the fingerprint carried for the confirmation dialog", got.Detail)
	}
}

func TestIPCErrorHostKeyDetailCarriesPresentedKey(t *testing.T) {
	presented := ssh.HostKey{Host: "203.0.113.10", Port: 2222, KeyType: "ssh-ed25519", Fingerprint: "SHA256:abc", Key: "ZmFrZS1rZXktdGVzdA=="}
	for _, pending := range []bool{true, false} {
		keyErr := &ssh.HostKeyError{Pending: pending, Presented: presented}
		got := IPCError(keyErr)
		if got.Code != ipc.CodeHostKeyPending {
			t.Fatalf("pending=%v code = %s, want host_key_pending", pending, got.Code)
		}
		encoded, err := json.Marshal(got.Detail)
		if err != nil {
			t.Fatalf("detail is not serializable: %v", err)
		}
		var detail struct {
			KeyType     string `json:"keyType"`
			Fingerprint string `json:"fingerprint"`
			Key         string `json:"key"`
		}
		if err := json.Unmarshal(encoded, &detail); err != nil {
			t.Fatalf("detail is malformed: %v", err)
		}
		if detail.Key != presented.Key || detail.KeyType != presented.KeyType || detail.Fingerprint != presented.Fingerprint {
			t.Fatalf("pending=%v detail = %+v, want the presented key material", pending, detail)
		}
	}
}

func TestStatusEventErrorUsesUserMessage(t *testing.T) {
	connected := &Session{ID: "s1"}
	connectErr := &ssh.ConnectError{Kind: ssh.ErrorKindRefused, Op: "dial", Host: "203.0.113.10", Port: 22, Err: errors.New("dial tcp: connect: connection refused")}
	event := connected.statusEventLocked(StatusFailed, connectErr)
	if event.Error != connectErr.UserMessage() {
		t.Fatalf("status event error = %q, want %q", event.Error, connectErr.UserMessage())
	}
	if !strings.Contains(event.Error, "refused the connection") {
		t.Fatalf("status event error = %q, want actionable guidance", event.Error)
	}
	plain := connected.statusEventLocked(StatusFailed, errors.New("boom"))
	if plain.Error != "boom" {
		t.Fatalf("unknown cause error = %q, want raw text for logs", plain.Error)
	}
}
