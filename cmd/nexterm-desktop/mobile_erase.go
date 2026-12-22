package main

import (
	"context"
	"errors"
	"fmt"
	"html"
	"io"
	"net/http"
	"os"
	"sync/atomic"

	production "github.com/Hello-CTF/NexTerm/internal/app/production"
	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/msg"
	"github.com/Hello-CTF/NexTerm/internal/platform"
)

// applyPendingMobileErase finishes an erase that ended early, and removes what the process that erased still wrote
// after it. Unlike on a desktop, no other instance can be running: the system starts one process per app, and asking
// for the process id in the marker is not reliable in the iOS sandbox.
//
// secureItemsRequired keeps the marker until the secure items are gone. That is iOS, whose Keychain survives even an
// uninstall. A broken Android Keystore must not lock the user out for good: its keys are unreadable then.
func applyPendingMobileErase(dataDir string, extraPaths []string, secureItemsRequired bool, eraseSecureItems func() error) error {
	if !platform.LocalResetPending(dataDir) {
		return nil
	}
	if err := eraseSecureItems(); err != nil {
		if secureItemsRequired {
			// The files go now; only the marker waits for the next try.
			err = errors.Join(err, platform.EraseLocalDataNow(dataDir, extraPaths...))
			return fmt.Errorf("local data could not be erased completely; close NexTerm and open it again to finish: %w", err)
		}
		fmt.Fprintln(os.Stderr, "nexterm-desktop: erase secure items:", err)
	}
	_, err := platform.ApplyLocalReset(dataDir, extraPaths...)
	var leftover *platform.LocalResetLeftoverError
	if errors.As(err, &leftover) {
		fmt.Fprintln(os.Stderr, "nexterm-desktop:", leftover.Error())
		return nil
	}
	if err != nil {
		return fmt.Errorf("local data could not be erased completely; close NexTerm and open it again to finish: %w", err)
	}
	return nil
}

// mobileErase erases the local data of a mobile app in the running process. The app cannot relaunch itself, and a
// suspended app may not start again for days, so the data goes at once and the marker makes the next start check
// again. Afterwards the process only serves a page that asks to close and reopen the app. It is nil on a desktop.
type mobileErase struct {
	dataDir  string
	paths    func() []string
	shutdown func() error
	closeLog func() error
	page     atomic.Pointer[string]
}

func newMobileErase(dataDir string, closeLog func() error) *mobileErase {
	if !platform.IsMobile() {
		return nil
	}
	return &mobileErase{dataDir: dataDir, closeLog: closeLog, paths: func() []string { return platform.MobileErasePaths(false) }}
}

func (m *mobileErase) finisher() func(context.Context, production.LocalEraseScreen) error {
	if m == nil {
		return nil
	}
	return m.finish
}

func (m *mobileErase) finished() bool { return m != nil && m.page.Load() != nil }

func (m *mobileErase) finish(_ context.Context, screen production.LocalEraseScreen) error {
	complete := screen
	complete.Incomplete = ""
	page := erasedPage(complete)
	if !m.page.CompareAndSwap(nil, &page) {
		return nil
	}
	// A component that did not stop in time may still write; the next start removes that.
	closeErr := errors.Join(m.shutdown(), m.closeLog())
	eraseErr := platform.EraseLocalDataNow(m.dataDir, m.paths()...)
	if err := errors.Join(closeErr, eraseErr); err != nil {
		fmt.Fprintln(os.Stderr, "nexterm-desktop: erase local data:", err)
	}
	if eraseErr != nil {
		page := erasedPage(screen)
		m.page.Store(&page)
	}
	return nil
}

func erasedError() *ipc.Error {
	return ipc.NewError(ipc.CodeUnsupported, msg.T("The data on this device was erased. Close NexTerm and open it again."))
}

// guard replaces every page and asset of the app once its data was erased, so a reload cannot bring the app back.
func (m *mobileErase) guard(next http.Handler, shutdown func() error) http.Handler {
	if m == nil {
		return next
	}
	m.shutdown = shutdown
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		page := m.page.Load()
		if page == nil {
			next.ServeHTTP(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		_, _ = io.WriteString(w, *page)
	})
}

// erasedPage also clears the web view storage: the interface may have saved state between its own clearing and the
// reload, and its open databases are closed only now.
func erasedPage(screen production.LocalEraseScreen) string {
	if screen.Title == "" {
		screen.Title = "NexTerm was erased on this device"
	}
	if screen.Body == "" {
		screen.Body = "Close NexTerm completely and open it again."
	}
	if screen.Lang == "" {
		screen.Lang = "en"
	}
	incomplete := ""
	if screen.Incomplete != "" {
		incomplete = "<p>" + html.EscapeString(screen.Incomplete) + "</p>"
	}
	title := html.EscapeString(screen.Title)
	return `<!doctype html>
<html lang="` + html.EscapeString(screen.Lang) + `">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1, viewport-fit=cover">
<meta name="color-scheme" content="light dark">
<title>` + title + `</title>
<style>
body { margin: 0; min-height: 100vh; display: grid; place-content: center; box-sizing: border-box; font-family: system-ui, sans-serif; line-height: 1.6;
  padding: calc(24px + env(safe-area-inset-top)) calc(24px + env(safe-area-inset-right)) calc(24px + env(safe-area-inset-bottom)) calc(24px + env(safe-area-inset-left)); }
main { max-width: 420px; }
h1 { font-size: 22px; line-height: 1.3; }
</style>
</head>
<body>
<main role="alert"><h1>` + title + `</h1><p>` + html.EscapeString(screen.Body) + `</p>` + incomplete + `</main>
<script>
(async function () {
  try { localStorage.clear(); sessionStorage.clear(); } catch (e) {}
  try { for (const db of await indexedDB.databases()) if (db.name) indexedDB.deleteDatabase(db.name); } catch (e) {}
  try { for (const key of await caches.keys()) await caches.delete(key); } catch (e) {}
})();
</script>
</body>
</html>`
}
