package vault

import (
	"context"
	"encoding/base64"
	"strings"
)

// DiscardSystemProtection locks the vault and deletes the copy of the data key that system protection keeps
// outside the database (the macOS Keychain entry). Windows DPAPI and the platforms without system protection
// keep nothing outside the database, so for them it only locks. It is meant for erasing this device: the
// envelope left in the database can no longer be opened afterwards.
func (v *Vault) DiscardSystemProtection(ctx context.Context) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.clearKeysLocked()
	// The stored mode, not v.mode, which Load resets when the automatic unlock fails: only a system-protected
	// vault keeps its envelope outside the database; a protection-password vault wraps it with its own key.
	mode, _, err := v.store.SettingGet(ctx, settingMode)
	if err != nil {
		return err
	}
	if Mode(strings.TrimSpace(mode)) != ModeDPAPI {
		return nil
	}
	encoded, found, err := v.store.SettingGet(ctx, settingEnvelope)
	if err != nil {
		return err
	}
	encoded = strings.TrimSpace(encoded)
	if !found || encoded == "" {
		return nil
	}
	envelope, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		return err
	}
	discarder, ok := v.protector.(envelopeDiscarder)
	if !ok {
		return nil
	}
	return discarder.Discard(envelope)
}
