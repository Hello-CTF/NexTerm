package update

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

type payloadEntry struct {
	name, body string
	kind       byte
}

func payloadTar(t *testing.T, entries ...payloadEntry) *tar.Reader {
	t.Helper()
	var b bytes.Buffer
	w := tar.NewWriter(&b)
	for _, e := range entries {
		kind := e.kind
		if kind == 0 {
			kind = tar.TypeReg
		}
		size := int64(len(e.body))
		if kind != tar.TypeReg {
			size = 0
		}
		if err := w.WriteHeader(&tar.Header{Name: e.name, Mode: 0755, Size: size, Typeflag: kind}); err != nil {
			t.Fatal(err)
		}
		if size > 0 {
			if _, err := w.Write([]byte(e.body)); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return tar.NewReader(&b)
}
func writePayloadFile(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0755); err != nil {
		t.Fatal(err)
	}
}
func requirePayloadFile(t *testing.T, path, body string) {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil || string(b) != body {
		t.Fatalf("%s: %q, %v", path, b, err)
	}
}

func TestLinuxPayloadReplacesExecutableOrLeavesItIntact(t *testing.T) {
	executable := payloadEntry{"usr/bin/nexterm-desktop", "new", 0}
	for _, test := range []struct {
		name         string
		entries      []payloadEntry
		cancel, fail bool
	}{
		{name: "executable", entries: []payloadEntry{executable}},
		{name: "other entries ignored", entries: []payloadEntry{{"usr/share/doc/nexterm/copyright", "doc", 0}, {"usr/bin", "", tar.TypeDir}, executable}},
		{name: "missing executable", entries: []payloadEntry{{"usr/share/doc/nexterm/copyright", "doc", 0}}, fail: true},
		{name: "duplicate", entries: []payloadEntry{executable, executable}, fail: true},
		{name: "symlink", entries: []payloadEntry{{"usr/bin/nexterm-desktop", "", tar.TypeSymlink}}, fail: true},
		{name: "canceled", entries: []payloadEntry{executable}, cancel: true, fail: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			dir := t.TempDir()
			exe := filepath.Join(dir, "nexterm-desktop")
			writePayloadFile(t, exe, "old")
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if test.cancel {
				cancel()
			}
			err := installLinuxPayload(ctx, payloadTar(t, test.entries...), exe)
			if test.fail {
				if err == nil {
					t.Fatal("expected failure")
				}
				requirePayloadFile(t, exe, "old")
			} else {
				if err != nil {
					t.Fatal(err)
				}
				requirePayloadFile(t, exe, "new")
			}
			if staged, _ := filepath.Glob(filepath.Join(dir, ".nexterm-update-*")); len(staged) != 0 {
				t.Fatalf("staging directory remains: %v", staged)
			}
		})
	}
}

func TestWindowsPayloadRollsBackExecutable(t *testing.T) {
	for _, mode := range []string{"success", "installer error", "missing executable"} {
		t.Run(mode, func(t *testing.T) {
			dir := t.TempDir()
			exe := filepath.Join(dir, "nexterm.exe")
			writePayloadFile(t, exe, "old")
			err := installWindowsPayload(exe, func() error {
				if _, err := os.Stat(exe); !errors.Is(err, os.ErrNotExist) {
					t.Fatal("running executable not moved aside")
				}
				if mode == "missing executable" {
					return nil
				}
				writePayloadFile(t, exe, "new")
				if mode == "installer error" {
					return errors.New("failed installer")
				}
				return nil
			})
			if mode == "success" {
				if err != nil {
					t.Fatal(err)
				}
				requirePayloadFile(t, exe, "new")
			} else {
				if err == nil {
					t.Fatal("expected failure")
				}
				requirePayloadFile(t, exe, "old")
			}
			requireNoWindowsBackups(t, dir)
		})
	}
}

func TestWindowsPayloadSweepsStaleBackups(t *testing.T) {
	dir := t.TempDir()
	exe := filepath.Join(dir, "nexterm.exe")
	writePayloadFile(t, exe, "old")
	writePayloadFile(t, filepath.Join(dir, windowsBackupPrefix+"stale", "nexterm.exe"), "stale")
	writePayloadFile(t, filepath.Join(dir, "unrelated", "keep"), "keep")
	if err := installWindowsPayload(exe, func() error {
		writePayloadFile(t, exe, "new")
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	requireNoWindowsBackups(t, dir)
	requirePayloadFile(t, filepath.Join(dir, "unrelated", "keep"), "keep")
}

func requireNoWindowsBackups(t *testing.T, dir string) {
	t.Helper()
	matches, err := filepath.Glob(filepath.Join(dir, windowsBackupPrefix+"*"))
	if err != nil || len(matches) != 0 {
		t.Fatalf("stale update backups remain: %v %v", matches, err)
	}
}
