package production

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/platform"
	"github.com/Hello-CTF/NexTerm/internal/shellenv"
	syncservice "github.com/Hello-CTF/NexTerm/internal/sync"
)

func eraseDispatcher(t *testing.T, service *localEraseService) *ipc.Dispatcher {
	t.Helper()
	dispatcher := ipc.NewDispatcher()
	if err := service.registerCommands(dispatcher); err != nil {
		t.Fatal(err)
	}
	return dispatcher
}

func requireEraseError(t *testing.T, response ipc.Response, code ipc.Code) {
	t.Helper()
	if response.OK || response.Error == nil || response.Error.Code != code {
		t.Fatalf("response = %+v, want error %s", response, code)
	}
}

func TestLocalEraseIsRefusedOutsideTheDesktopOwner(t *testing.T) {
	for _, tc := range []struct {
		name    string
		service *localEraseService
		ctx     context.Context
		code    ipc.Code
	}{
		{"server", &localEraseService{desktop: false, dataDir: t.TempDir()}, context.Background(), ipc.CodeUnsupported},
		{"multi-user", &localEraseService{desktop: true, multiUser: true, dataDir: t.TempDir()}, context.Background(), ipc.CodeForbidden},
		{"owner-scoped", &localEraseService{desktop: true, dataDir: t.TempDir()}, ipc.WithUserID(context.Background(), "user-1"), ipc.CodeForbidden},
	} {
		t.Run(tc.name, func(t *testing.T) {
			signedOut := false
			tc.service.signOut = func(context.Context) (syncservice.EraseSignOut, error) {
				signedOut = true
				return syncservice.EraseSignOut{}, nil
			}
			dispatcher := eraseDispatcher(t, tc.service)
			for _, command := range []string{"local_data_erase_prepare", "local_data_erase_restart"} {
				requireEraseError(t, dispatcher.Dispatch(tc.ctx, ipc.Request{Command: command}, ipc.Environment{}), tc.code)
			}
			if signedOut || platform.LocalResetPending(tc.service.dataDir) {
				t.Fatal("a refused erase changed something")
			}
		})
	}
}

func TestLocalEraseServerModeRefusesThroughTheProductionModule(t *testing.T) {
	service := newLocalEraseService(ProductionServices{desktop: false, dataDir: t.TempDir()})
	requireEraseError(t, dispatchStoreTest(eraseDispatcher(t, service), "local_data_erase_prepare", `null`), ipc.CodeUnsupported)
}

func TestLocalErasePrepareReportsRemoteFailureAndSchedulesTheErase(t *testing.T) {
	dataDir := t.TempDir()
	var steps []string
	restarted := false
	service := &localEraseService{
		desktop: true,
		dataDir: dataDir,
		signOut: func(context.Context) (syncservice.EraseSignOut, error) {
			steps = append(steps, "sign-out")
			return syncservice.EraseSignOut{Remote: syncservice.RemoteSignOutFailed, RemoteErr: errors.New("server unreachable")}, nil
		},
		stopHelper: func(context.Context) error {
			if !platform.LocalResetPending(dataDir) {
				t.Error("helper stopped before the erase was scheduled")
			}
			steps = append(steps, "helper")
			return errors.New("helper busy")
		},
		discardVault: func(context.Context) error {
			if !platform.LocalResetPending(dataDir) {
				t.Error("keychain entry discarded before the erase was scheduled")
			}
			steps = append(steps, "vault")
			return nil
		},
		restart: func(context.Context, LocalEraseScreen) error {
			restarted = true
			return nil
		},
	}
	dispatcher := eraseDispatcher(t, service)
	requireEraseError(t, dispatchStoreTest(dispatcher, "local_data_erase_restart", `null`), ipc.CodeBadParam)

	var result localErasePrepareResult
	requireStoreTestResponse(t, dispatchStoreTest(dispatcher, "local_data_erase_prepare", `null`), &result)
	if result.RemoteSignOut != "failed" || result.RemoteError != "server unreachable" || !result.CanRestart {
		t.Fatalf("result = %+v", result)
	}
	if len(result.Skipped) != 1 {
		t.Fatalf("skipped = %v, want the helper step", result.Skipped)
	}
	if !slices.Equal(steps, []string{"sign-out", "helper", "vault"}) {
		t.Fatalf("steps = %v", steps)
	}
	if !platform.LocalResetPending(dataDir) {
		t.Fatal("erase marker missing after prepare")
	}
	var empty struct{}
	requireStoreTestResponse(t, dispatchStoreTest(dispatcher, "local_data_erase_restart", `null`), &empty)
	if !restarted {
		t.Fatal("restart did not relaunch")
	}
}

func TestLocalEraseWithoutRestartSupportAsksForAManualRestart(t *testing.T) {
	service := &localEraseService{desktop: true, dataDir: t.TempDir()}
	dispatcher := eraseDispatcher(t, service)
	var result localErasePrepareResult
	requireStoreTestResponse(t, dispatchStoreTest(dispatcher, "local_data_erase_prepare", `null`), &result)
	if result.CanRestart || result.RemoteSignOut != "none" {
		t.Fatalf("result = %+v", result)
	}
	requireEraseError(t, dispatchStoreTest(dispatcher, "local_data_erase_restart", `null`), ipc.CodeUnsupported)
}

// The names the app uses for its data directory entries must stay on the erase list.
func TestLocalEraseListNamesTheDataDirectoryConstants(t *testing.T) {
	for _, name := range []string{
		deviceInstallName, stateRulesIdentityName, inventoryWatchStoreFileName,
		shellenv.ShellFileName, shellenv.StatusFileName,
	} {
		if !slices.Contains(platform.LocalDataEntries, name) {
			t.Errorf("%q is not on platform.LocalDataEntries", name)
		}
	}
}
