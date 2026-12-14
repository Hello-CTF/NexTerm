//go:build unix

package fleetserver

import (
	"net/http"
	"testing"
)

// The legacy share-link, device-link and public token routes were removed: they 404 and never reach token lookup or any
// data path.
func TestLegacyShareLinkRoutesRetired(t *testing.T) {
	f := newHTTPFixture(t, false)
	owner := f.createUser(t, "retired-link-owner")
	session := f.session(t, owner)

	calls := []httpCall{
		f.call(t, http.MethodGet, "/share/links", nil, session, ""),
		f.call(t, http.MethodPost, "/share/links/legacy-id/revoke", nil, session, session.csrf),
		f.call(t, http.MethodPost, "/share/device-links", map[string]any{"device_id": "legacy-device"}, session, session.csrf),
		f.call(t, http.MethodGet, "/share/device-links", nil, session, ""),
		f.call(t, http.MethodPost, "/share/device-links/legacy-id/revoke", nil, session, session.csrf),
		f.call(t, http.MethodGet, "/share/public/device/legacy-token", nil, nil, ""),
		f.call(t, http.MethodGet, "/share/public/legacy-session-token", nil, nil, ""),
	}
	for i, call := range calls {
		if call.status != http.StatusNotFound && call.status != http.StatusMethodNotAllowed {
			t.Fatalf("retired link call %d status = %d, want 404 or 405 (body %v)", i, call.status, call.body)
		}
	}
}
