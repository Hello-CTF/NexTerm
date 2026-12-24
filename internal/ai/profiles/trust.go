package profiles

import (
	"context"
	"errors"
	"log/slog"
	"strings"

	"github.com/Hello-CTF/NexTerm/internal/ai/guard"
	"github.com/Hello-CTF/NexTerm/internal/ai/owner"
	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/store"
)

// Trust keeps the records of where a person sent text from this installation; *store.Store implements it.
type Trust interface {
	ConnectionTrusted(ctx context.Context, ownerID, kind, subjectID, fingerprint string) (bool, error)
	ConnectionTrustRecord(ctx context.Context, ownerID, kind, subjectID, fingerprint string) error
}

// WithTrust keeps runs with nobody present from a profile whose address no person used here.
func WithTrust(trust Trust) Option {
	return func(value *options) { value.trust = trust }
}

func (p Profile) fingerprint() string {
	p = p.Normalized()
	proxy := ""
	if p.Proxy != nil {
		proxy = *p.Proxy
	}
	return store.AIProfileFingerprint(string(p.Kind), p.BaseURL, proxy)
}

// requireTrust refuses a profile in a scheduled or event-triggered run while its address is not on record. A chat is
// never refused.
func (m *Manager) requireTrust(ctx context.Context, ownerID string, profile Profile) error {
	if m.trust == nil || !guard.UnattendedFrom(ctx) {
		return nil
	}
	known, err := m.trust.ConnectionTrusted(ctx, ownerID, store.ConnectionTrustAIProfile, profile.ID, profile.fingerprint())
	if err != nil {
		return err
	}
	if !known {
		return store.AIProfileUnconfirmed(profile.ID, profile.Name)
	}
	return nil
}

func (m *Manager) recordTrust(ctx context.Context, ownerID string, profile Profile) {
	if m.trust == nil || guard.UnattendedFrom(ctx) {
		return
	}
	if err := m.trust.ConnectionTrustRecord(ctx, ownerID, store.ConnectionTrustAIProfile, profile.ID, profile.fingerprint()); err != nil {
		slog.Warn("record the used AI profile failed; scheduled runs will not use it", "profile", profile.ID, "error", err)
	}
}

// ConfirmUse notes that a person sends a message to the profile now, the active one when id is empty.
func (m *Manager) ConfirmUse(ctx context.Context, id string) {
	ownerID, err := owner.ID(ctx, m.shared)
	if err != nil {
		return
	}
	profile, found, err := m.Profile(ctx, id)
	if id == "" {
		profile, found, err = m.ActiveProfile(ctx)
	}
	if err == nil && found {
		m.recordTrust(ctx, ownerID, profile)
	}
}

// TakeOverTrust records every profile an installation from before the records has, for each account, once.
func TakeOverTrust(ctx context.Context, database *store.Store) error {
	return database.ConnectionTrustTakeOver(ctx, store.ConnectionTrustAIProfile, func(ctx context.Context) ([]store.ConnectionTrustSubject, error) {
		owners := []string{""}
		prefix := store.AIProfilesSettingKeyForUser("x")
		prefix = strings.TrimSuffix(prefix, "x")
		settings, err := database.SettingRowsWithPrefix(ctx, prefix)
		if err != nil {
			return nil, err
		}
		for _, setting := range settings {
			owners = append(owners, strings.TrimPrefix(setting.Key, prefix))
		}
		var rows []store.ConnectionTrustSubject
		for _, ownerID := range owners {
			result, err := load(ctx, database, ownerID)
			var appErr *ipc.Error
			if errors.As(err, &appErr) && appErr.Code == ipc.CodeDB {
				return nil, err
			}
			if err != nil {
				// The profiles cannot be read, so no run can use them either.
				slog.Warn("AI profiles were not taken over; use one in a chat before a scheduled run needs it", "error", err)
				continue
			}
			for _, profile := range result.state.Profiles {
				rows = append(rows, store.ConnectionTrustSubject{OwnerID: ownerID, SubjectID: profile.ID, Fingerprint: profile.fingerprint()})
			}
		}
		return rows, nil
	})
}
