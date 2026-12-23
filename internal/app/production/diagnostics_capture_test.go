package production

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/applog"
	"github.com/Hello-CTF/NexTerm/internal/diagcapture"
	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/logmask"
	"github.com/Hello-CTF/NexTerm/internal/store"
	"github.com/Hello-CTF/NexTerm/internal/store/model"
)

func startTestCapture(t *testing.T, service *diagnosticsService) (*diagcapture.Session, *applog.Logger) {
	t.Helper()
	logger, err := applog.NewLogger(service.paths, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = logger.Close() })
	session, err := diagcapture.Start(context.Background(), service.paths, logger, diagcapture.Info{Mode: "test"}, diagcapture.Options{MaxDuration: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(session.Stop)
	return session, logger
}

func TestDiagnosticsPackOnARunningCaptureKeepsRecordingUntilStop(t *testing.T) {
	dispatcher, service := newDiagnosticsTestDispatcher(t, true)
	session, _ := startTestCapture(t, service)

	var packed diagnosticsPackDTO
	requireStoreTestResponse(t, dispatchDiagnostics(t.Context(), dispatcher, "diagnostics_pack", `{"path":`+quote(session.Dir())+`}`), &packed)
	if !packed.Recording || packed.UntilMs == 0 || packed.Path != session.Dir()+".zip" {
		t.Fatalf("%+v", packed)
	}
	var status diagnosticsStatusDTO
	requireStoreTestResponse(t, dispatchDiagnostics(t.Context(), dispatcher, "diagnostics_status", `null`), &status)
	if !status.Active {
		t.Fatal("packing ended the capture")
	}
	requireStoreTestResponse(t, dispatchDiagnostics(t.Context(), dispatcher, "diagnostics_stop", `null`), &status)
	if status.Active || diagcapture.Active() != nil {
		t.Fatal("stop did not end the capture")
	}
	requireStoreTestResponse(t, dispatchDiagnostics(t.Context(), dispatcher, "diagnostics_pack", `{"path":`+quote(session.Dir())+`}`), &packed)
	if packed.Recording {
		t.Fatalf("%+v", packed)
	}
	requireStoreTestResponse(t, dispatchDiagnostics(t.Context(), dispatcher, "diagnostics_stop", `null`), &status) // a second press is harmless
}

func TestDiagnosticsStopAndSaveNeedPermission(t *testing.T) {
	dispatcher, _ := newDiagnosticsTestDispatcher(t, false)
	member := ipc.WithRole(ipc.WithUserID(t.Context(), "u1"), "member")
	for command, args := range map[string]string{"diagnostics_stop": `null`, "diagnostics_save_archive": `{"path":"a.zip","target":"id/a.zip"}`} {
		if response := dispatchDiagnostics(member, dispatcher, command, args); response.OK || response.Error.Code != ipc.CodeForbidden {
			t.Errorf("%s: %+v", command, response)
		}
	}
}

type stagedDownloads struct {
	dir   string
	limit error
}

func (s stagedDownloads) ResolveStagedPath(rel, _ string) (string, error) {
	return filepath.Join(s.dir, filepath.Base(rel)), nil
}

func (s stagedDownloads) ReserveStagedWrite(_, _ string, size int64) (int64, func(), error) {
	return size, func() {}, s.limit
}

func TestDiagnosticsSaveArchive(t *testing.T) {
	prepare := func(service *diagnosticsService) string {
		archive := filepath.Join(diagcapture.Root(service.paths), "20260101T000000Z.zip")
		if err := os.MkdirAll(filepath.Dir(archive), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(archive, []byte("zip"), 0o600); err != nil {
			t.Fatal(err)
		}
		return archive
	}
	save := func(ctx context.Context, dispatcher *ipc.Dispatcher, path, target string) ipc.Response {
		return dispatchDiagnostics(ctx, dispatcher, "diagnostics_save_archive", `{"path":`+quote(path)+`,"target":`+quote(target)+`}`)
	}

	desktop, service := newDiagnosticsTestDispatcher(t, true)
	archive, target := prepare(service), filepath.Join(t.TempDir(), "copy.zip")
	for _, to := range []string{target, target, archive} { // over an earlier copy, and onto itself
		if response := save(t.Context(), desktop, archive, to); !response.OK {
			t.Fatalf("save to %s: %+v", to, response.Error)
		}
		if data, err := os.ReadFile(to); err != nil || string(data) != "zip" {
			t.Fatalf("%s: %q, %v", to, data, err)
		}
	}
	if response := save(t.Context(), desktop, filepath.Join(service.paths.DataDir, "other.db"), target); response.OK {
		t.Fatal("only archives of recordings may be saved")
	}

	server, serverService := newDiagnosticsTestDispatcher(t, false)
	admin := ipc.WithRole(ipc.WithUserID(t.Context(), "u2"), "superadmin")
	downloads := stagedDownloads{dir: t.TempDir()}
	serverService.staged = downloads
	archive = prepare(serverService)
	if response := save(admin, server, archive, "id1/copy.zip"); !response.OK {
		t.Fatalf("staged save: %+v", response.Error)
	}
	if data, _ := os.ReadFile(filepath.Join(downloads.dir, "copy.zip")); string(data) != "zip" {
		t.Fatalf("staged file: %q", data)
	}
	if response := save(admin, server, archive, filepath.Join(t.TempDir(), "x.zip")); response.OK {
		t.Fatal("the browser must not name a file of the server")
	}
	serverService.staged = stagedDownloads{dir: downloads.dir, limit: errors.New("quota")}
	if response := save(admin, server, archive, "id2/copy2.zip"); response.OK {
		t.Fatal("the staging quota was ignored")
	}
}

func TestPrivateNamesComeFromTheStore(t *testing.T) {
	database, err := store.Open(t.Context(), filepath.Join(t.TempDir(), "names.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	host, username := "zeus.example.com", "deploy"
	if err := database.Query().AssetRow.WithContext(t.Context()).Create(&model.AssetRow{ID: "a1", Kind: "ssh", Name: "Billing Server", Host: &host, Username: &username, OptionsJSON: "{}"}); err != nil {
		t.Fatal(err)
	}
	if err := database.Query().AssetGroupRow.WithContext(t.Context()).Create(&model.AssetGroupRow{ID: "g1", Name: "Payroll"}); err != nil {
		t.Fatal(err)
	}
	names, err := privateNames(t.Context(), database)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []logmask.Name{{Kind: "asset", Value: "Billing Server"}, {Kind: "host", Value: host}, {Kind: "user", Value: username}, {Kind: "group", Value: "Payroll"}} {
		if !slices.Contains(names, want) {
			t.Errorf("%+v is missing", want)
		}
	}

	_, service := newDiagnosticsTestDispatcher(t, true)
	session, logger := startTestCapture(t, service)
	nameRunningCapture(database)
	logger.Warn("asset is gone", "error", "open Billing Server failed for payroll")
	session.Stop()
	log, err := os.ReadFile(filepath.Join(session.Dir(), "app.debug.log"))
	if err != nil || !strings.Contains(string(log), "asset is gone") || strings.Contains(string(log), "Billing") || strings.Contains(string(log), "payroll") {
		t.Fatalf("%v: %s", err, log)
	}
}

func TestDiagnosticsPackAsksWhenTheNamesCannotBeRead(t *testing.T) {
	dispatcher, service := newDiagnosticsTestDispatcher(t, true)
	session, _ := startTestCapture(t, service)
	session.Stop()
	database, err := store.Open(t.Context(), filepath.Join(t.TempDir(), "names.db"))
	if err != nil {
		t.Fatal(err)
	}
	reads := 0
	service.names = func(ctx context.Context) ([]logmask.Name, error) {
		reads++
		return privateNames(ctx, database)
	}
	pack := func(extra string) (packed diagnosticsPackDTO) {
		requireStoreTestResponse(t, dispatchDiagnostics(t.Context(), dispatcher, "diagnostics_pack", `{"path":`+quote(session.Dir())+extra+`}`), &packed)
		return packed
	}
	if packed := pack(""); packed.NamesMissing || packed.Path == "" || reads != 1 {
		t.Fatalf("%+v after %d reads", packed, reads)
	}
	_ = database.Close()
	if packed := pack(""); !packed.NamesMissing || packed.Path != "" || reads != 3 {
		t.Fatalf("%+v after %d reads", packed, reads)
	}
	if packed := pack(`,"withoutNames":true`); !packed.NamesMissing || packed.Path == "" {
		t.Fatalf("%+v", packed)
	}
}

func TestDiagnosticsPackSaysThatTheRecordWasDeleted(t *testing.T) {
	dispatcher, service := newDiagnosticsTestDispatcher(t, true)
	session, _ := startTestCapture(t, service)
	session.Stop()
	service.names = func(context.Context) ([]logmask.Name, error) { return nil, os.RemoveAll(session.Dir()) }
	response := dispatchDiagnostics(t.Context(), dispatcher, "diagnostics_pack", `{"path":`+quote(session.Dir())+`}`)
	if response.OK || response.Error.Code != ipc.CodeNotFound || !strings.Contains(response.Error.Message, "deleted while") {
		t.Fatalf("%+v", response)
	}
}
