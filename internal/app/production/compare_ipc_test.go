package production

import (
	"context"
	"strings"
	"testing"

	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/store"
	syncservice "github.com/Hello-CTF/NexTerm/internal/sync"
	"github.com/Hello-CTF/NexTerm/internal/vault"
)

// TestSyncCompareCommandWithoutLinkRejected: with no sync link configured, the business layer truthfully rejects (bad_param),
// proving the command really reaches sync.Service.Compare through the dispatcher.
func TestSyncCompareCommandWithoutLinkRejected(t *testing.T) {
	production := newUpdateTestProduction(t, true, nil)
	response := dispatchHostKeyTest(t, production, "sync_compare", `null`)
	if response.OK {
		t.Fatal("compare without link must fail")
	}
	if response.Error == nil || response.Error.Code != ipc.CodeBadParam {
		t.Fatalf("error=%+v", response.Error)
	}
	if !strings.Contains(response.Error.Message, "sync link") {
		t.Fatalf("message=%q", response.Error.Message)
	}
}

// TestSyncCompareCommandNonDesktopRejected: non-desktop (server mode) is rejected - comparison depends on the desktop engine session.
func TestSyncCompareCommandNonDesktopRejected(t *testing.T) {
	ctx := t.Context()
	database, err := store.OpenInMemory(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	credentialVault := vault.Load(ctx, database)
	syncService := syncservice.New(database, credentialVault, syncservice.WithMetadata("test", false))

	dispatcher := ipc.NewDispatcher()
	if err := registerSyncCompareCommands(dispatcher, syncService); err != nil {
		t.Fatal(err)
	}
	if err := registerSyncCompareCommands(dispatcher, syncService); err == nil {
		t.Fatal("duplicate sync_compare registration must fail")
	}
	response := dispatcher.Dispatch(context.Background(), ipc.Request{Command: "sync_compare"}, ipc.Environment{})
	if response.OK {
		t.Fatal("non-desktop compare must fail")
	}
	if response.Error == nil || response.Error.Code != ipc.CodeUnsupported {
		t.Fatalf("error=%+v", response.Error)
	}
	response = dispatcher.Dispatch(context.Background(), ipc.Request{Command: syncservice.CommandRepairUndecryptable}, ipc.Environment{})
	if response.OK || response.Error == nil || response.Error.Code != ipc.CodeUnsupported {
		t.Fatalf("non-desktop repair error=%+v", response.Error)
	}
}
