package main

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	production "github.com/Hello-CTF/NexTerm/internal/app/production"
	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/platform"
)

func exists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

func pendingMobileErase(t *testing.T) (dataDir, outside string) {
	t.Helper()
	dataDir, outside = t.TempDir(), filepath.Join(t.TempDir(), "picked")
	writeEraseTestFile(t, filepath.Join(dataDir, "data.db"))
	writeEraseTestFile(t, filepath.Join(outside, "key.pem"))
	if err := platform.RequestLocalReset(dataDir); err != nil {
		t.Fatal(err)
	}
	return dataDir, outside
}

func TestApplyPendingMobileEraseFinishesAnInterruptedErase(t *testing.T) {
	dataDir, outside := pendingMobileErase(t)
	erased := 0
	secure := func() error { erased++; return nil }
	if err := applyPendingMobileErase(dataDir, []string{outside}, true, secure); err != nil {
		t.Fatal(err)
	}
	if erased != 1 || exists(filepath.Join(dataDir, "data.db")) || exists(outside) || platform.LocalResetPending(dataDir) {
		t.Fatalf("erase incomplete: secure items %d, marker %v", erased, platform.LocalResetPending(dataDir))
	}
	// The start after that keeps the new data.
	writeEraseTestFile(t, filepath.Join(dataDir, "data.db"))
	if err := applyPendingMobileErase(dataDir, []string{outside}, true, secure); err != nil {
		t.Fatal(err)
	}
	if erased != 1 || !exists(filepath.Join(dataDir, "data.db")) {
		t.Fatal("erased again without a marker")
	}
}

func TestApplyPendingMobileEraseAndSecureItems(t *testing.T) {
	failing := func() error { return errors.New("status -25308") }

	dataDir, outside := pendingMobileErase(t)
	if err := applyPendingMobileErase(dataDir, []string{outside}, true, failing); err == nil {
		t.Fatal("iOS started although its Keychain items are still there")
	}
	if exists(filepath.Join(dataDir, "data.db")) || exists(outside) {
		t.Fatal("the old files stay on a device whose Keychain refuses")
	}
	if !platform.LocalResetPending(dataDir) {
		t.Fatal("the marker is gone, so the next start does not try again")
	}
	dataDir, outside = pendingMobileErase(t)
	if err := applyPendingMobileErase(dataDir, []string{outside}, false, failing); err != nil {
		t.Fatalf("a broken Android Keystore keeps the app from starting: %v", err)
	}
	if exists(filepath.Join(dataDir, "data.db")) || platform.LocalResetPending(dataDir) {
		t.Fatal("erase incomplete")
	}
}

func getErased(t *testing.T, handler http.Handler, path string) string {
	t.Helper()
	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodGet, path, nil)
	request.Header.Set("If-None-Match", "*")
	handler.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusOK {
		t.Fatalf("GET %s = %d", path, recorder.Code)
	}
	return recorder.Body.String()
}

func TestMobileEraseLeavesOnlyTheReopenPage(t *testing.T) {
	dataDir, outside := pendingMobileErase(t)
	var steps []string
	step := func(name string) func() error {
		return func() error {
			if !exists(filepath.Join(dataDir, "data.db")) {
				t.Errorf("%s ran after the files were removed", name)
			}
			steps = append(steps, name)
			return nil
		}
	}
	erase := &mobileErase{dataDir: dataDir, paths: func() []string { return []string{outside} }, closeLog: step("log")}
	app := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "the app") })
	handler := erase.guard(app, step("app"))
	if body := getErased(t, handler, "/"); body != "the app" {
		t.Fatalf("page before the erase = %q", body)
	}

	screen := production.LocalEraseScreen{Lang: "fr", Title: "Effacé <1>", Body: "Rouvrez NexTerm.", Incomplete: "Reste."}
	if err := erase.finisher()(context.Background(), screen); err != nil {
		t.Fatal(err)
	}
	if strings.Join(steps, ",") != "app,log" {
		t.Fatalf("steps = %v", steps)
	}
	if exists(filepath.Join(dataDir, "data.db")) || exists(outside) {
		t.Fatal("data left after the erase")
	}
	if !platform.LocalResetPending(dataDir) {
		t.Fatal("the marker must stay for the next start")
	}
	for _, path := range []string{"/", "/index.html", "/assets/app.js"} {
		body := getErased(t, handler, path)
		if !strings.Contains(body, `lang="fr"`) || !strings.Contains(body, "Effacé &lt;1&gt;") || !strings.Contains(body, "Rouvrez NexTerm.") || strings.Contains(body, "Reste.") {
			t.Fatalf("GET %s = %s", path, body)
		}
	}
	service := &Service{erase: erase}
	if response := service.Call(context.Background(), ipc.Request{Command: "app_info"}); response.OK || response.Error == nil {
		t.Fatalf("a command still runs after the erase: %+v", response)
	}
}

func TestMobileEraseTellsWhenFilesAreLeft(t *testing.T) {
	// Without the marker the removal is refused, which stands for any failure to remove.
	erase := &mobileErase{dataDir: t.TempDir(), paths: func() []string { return nil }, closeLog: func() error { return nil }}
	handler := erase.guard(http.NotFoundHandler(), func() error { return nil })
	if err := erase.finish(context.Background(), production.LocalEraseScreen{Incomplete: "Some files are left."}); err != nil {
		t.Fatal(err)
	}
	if body := getErased(t, handler, "/"); !strings.Contains(body, "Some files are left.") {
		t.Fatalf("page = %s", body)
	}
}

func TestDesktopHasNoMobileErase(t *testing.T) {
	erase := newMobileErase(t.TempDir(), nil)
	if erase != nil || erase.finisher() != nil || erase.finished() {
		t.Fatal("a desktop build relaunches instead of erasing in place")
	}
}
