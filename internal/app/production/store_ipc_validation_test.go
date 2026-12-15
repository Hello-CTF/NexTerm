package production

import (
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/store"
)

func TestAssetReadKeyFileValidationMessages(t *testing.T) {
	ctx := t.Context()
	database, err := store.OpenInMemory(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })

	dispatcher := ipc.NewDispatcher()
	if err := registerStoreCommands(dispatcher, database, nil, t.TempDir(), true); err != nil {
		t.Fatal(err)
	}
	path := t.TempDir() + "/oversized.key"
	if err := os.WriteFile(path, []byte(strings.Repeat("a", 64<<10+1)), 0o600); err != nil {
		t.Fatal(err)
	}
	response := dispatchStoreTest(dispatcher, "asset_read_key_file", `{"path":`+strconv.Quote(path)+`}`)
	if response.OK || response.Error == nil || response.Error.Code != ipc.CodeBadParam {
		t.Fatalf("oversized asset_read_key_file = %+v, want bad_param", response)
	}
	if response.Error.Message != "Argument error: The private key content exceeds the 64 KiB limit" {
		t.Fatalf("asset_read_key_file message = %q", response.Error.Message)
	}
}

func TestAssetReadKeyFileServerAssemblyRejected(t *testing.T) {
	ctx := t.Context()
	database, err := store.OpenInMemory(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	dispatcher := ipc.NewDispatcher()
	if err := registerStoreCommands(dispatcher, database, nil, t.TempDir(), false); err != nil {
		t.Fatal(err)
	}
	outside := t.TempDir() + "/server.key"
	if err := os.WriteFile(outside, []byte("SERVER SECRET"), 0o600); err != nil {
		t.Fatal(err)
	}
	response := dispatchStoreTest(dispatcher, "asset_read_key_file", `{"path":`+strconv.Quote(outside)+`}`)
	if response.OK || response.Error == nil || response.Error.Code != ipc.CodeUnsupported {
		t.Fatalf("server assembly asset_read_key_file = %+v, want unsupported", response)
	}
	if response.Error.Message != "Reading local key files is only available on the desktop app" {
		t.Fatalf("asset_read_key_file message = %q", response.Error.Message)
	}
}

func TestSnippetValidationMessages(t *testing.T) {
	ctx := t.Context()
	database, err := store.OpenInMemory(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	dispatcher := ipc.NewDispatcher()
	if err := registerStoreCommands(dispatcher, database, nil, t.TempDir(), true); err != nil {
		t.Fatal(err)
	}

	response := dispatchStoreTest(dispatcher, "snippet_create", `{"name":"","body":"echo hi"}`)
	if response.OK || response.Error == nil || response.Error.Code != ipc.CodeBadParam {
		t.Fatalf("empty snippet name = %+v, want bad_param", response)
	}
	if response.Error.Message != "Argument error: The snippet name cannot be empty" {
		t.Fatalf("snippet name message = %q", response.Error.Message)
	}

	response = dispatchStoreTest(dispatcher, "snippet_create", `{"name":"看日志","body":" "}`)
	if response.OK || response.Error == nil || response.Error.Code != ipc.CodeBadParam {
		t.Fatalf("empty snippet body = %+v, want bad_param", response)
	}
	if response.Error.Message != "Argument error: The snippet content cannot be empty" {
		t.Fatalf("snippet body message = %q", response.Error.Message)
	}
}
