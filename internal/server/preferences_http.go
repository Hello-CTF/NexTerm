package server

import (
	"encoding/json"
	"net/http"

	"github.com/Hello-CTF/NexTerm/internal/account"
	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/msg"
)

// preferenceUpdateRequest uses set/clear to express overwrite writes and "clear to inherit the default".
type preferenceUpdateRequest struct {
	Set   map[string]json.RawMessage `json:"set"`
	Clear []string                   `json:"clear"`
}

type preferenceScopeView struct {
	Defaults  map[string]json.RawMessage `json:"defaults"`
	Overrides map[string]json.RawMessage `json:"overrides"`
	Effective map[string]json.RawMessage `json:"effective"`
}

// mountPreferenceRoutes mounts account-level preference routes; like the account routes they are fully disabled under --auth=off,
// introducing no implicit user or implicit superadmin, and shared workspaces keep using per-end local preferences.
func (s *Server) mountPreferenceRoutes(mux *routeMux) {
	mux.Handle("GET /auth/preferences", s.accountGuard(s.requireAccountSession(http.HandlerFunc(s.servePreferencesGet))))
	mux.Handle("PUT /auth/preferences", s.accountGuard(s.requireAccountSession(s.requireAccountCSRF(http.HandlerFunc(s.servePreferencesPut)))))
}

func (s *Server) preferencesUnavailable(w http.ResponseWriter) {
	writeAccountError(w, http.StatusInternalServerError, ipc.NewError(ipc.CodeInternal, msg.T("Settings storage is unavailable")))
}

func (s *Server) writePreferenceScope(w http.ResponseWriter, r *http.Request, userID string) {
	defaults, err := s.preferences.Defaults(r.Context())
	if err != nil {
		writeAccountFailure(w, err)
		return
	}
	overrides, err := s.preferences.UserOverrides(r.Context(), userID)
	if err != nil {
		writeAccountFailure(w, err)
		return
	}
	writeAccountJSON(w, http.StatusOK, preferenceScopeView{
		Defaults:  defaults,
		Overrides: overrides,
		Effective: account.MergePreferences(defaults, overrides),
	})
}

// servePreferencesGet returns the session user's three preference layers: defaults + overrides + effective.
func (s *Server) servePreferencesGet(w http.ResponseWriter, r *http.Request) {
	if s.preferences == nil {
		s.preferencesUnavailable(w)
		return
	}
	s.writePreferenceScope(w, r, accountIdentityFrom(r.Context()).UserID)
}

// servePreferencesPut writes only the current session user's own overrides; the user identity comes from the server session only.
func (s *Server) servePreferencesPut(w http.ResponseWriter, r *http.Request) {
	if s.preferences == nil {
		s.preferencesUnavailable(w)
		return
	}
	var request preferenceUpdateRequest
	if err := decodeAccountJSON(w, r, &request); err != nil {
		writeAccountFailure(w, err)
		return
	}
	identity := accountIdentityFrom(r.Context())
	ctx := ipc.WithUserID(r.Context(), identity.UserID)
	if _, err := s.preferences.UpdateUserOverrides(ctx, identity.UserID, request.Set, request.Clear); err != nil {
		writeAccountFailure(w, err)
		return
	}
	if s.events != nil {
		keys := make([]string, 0, len(request.Set)+len(request.Clear))
		for key := range request.Set {
			keys = append(keys, key)
		}
		keys = append(keys, request.Clear...)
		_ = ipc.Emit(ipc.WithEventOwner(ctx, identity.UserID), s.events, ipc.TopicPreferencesChanged, ipc.PreferencesChangedEvent{
			OwnerID: identity.UserID,
			Keys:    keys,
		})
	}
	s.writePreferenceScope(w, r, identity.UserID)
}

type preferenceDefaultsView struct {
	Defaults map[string]json.RawMessage `json:"defaults"`
}

func (s *Server) serveAdminPreferencesGet(w http.ResponseWriter, r *http.Request) {
	if s.preferences == nil {
		s.preferencesUnavailable(w)
		return
	}
	defaults, err := s.preferences.Defaults(r.Context())
	if err != nil {
		writeAccountFailure(w, err)
		return
	}
	writeAccountJSON(w, http.StatusOK, preferenceDefaultsView{Defaults: defaults})
}

func (s *Server) serveAdminPreferencesPut(w http.ResponseWriter, r *http.Request) {
	if s.preferences == nil {
		s.preferencesUnavailable(w)
		return
	}
	var request preferenceUpdateRequest
	if err := decodeAccountJSON(w, r, &request); err != nil {
		writeAccountFailure(w, err)
		return
	}
	defaults, err := s.preferences.UpdateDefaults(r.Context(), request.Set, request.Clear)
	if err != nil {
		writeAccountFailure(w, err)
		return
	}
	for key := range request.Set {
		noteAdminAudit(r, "", key)
	}
	noteAdminAudit(r, "", request.Clear...)
	writeAccountJSON(w, http.StatusOK, preferenceDefaultsView{Defaults: defaults})
}
