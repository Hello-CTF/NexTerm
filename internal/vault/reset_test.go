package vault

import (
	"context"
	"testing"
)

func TestDiscardSystemProtectionDeletesTheStoredEnvelopeEntry(t *testing.T) {
	ctx := context.Background()
	db := testStore(t)
	protector := newEnvelopeProtector()
	v := loadTestVault(db, protector)
	if err := v.InitDPAPI(ctx, ""); err != nil {
		t.Fatal(err)
	}
	if protector.liveEntries() != 1 {
		t.Fatalf("live entries after init = %d", protector.liveEntries())
	}
	if err := v.DiscardSystemProtection(ctx); err != nil {
		t.Fatal(err)
	}
	if protector.liveEntries() != 0 {
		t.Fatalf("live entries after discard = %d, want 0", protector.liveEntries())
	}
	if v.Status().Unlocked {
		t.Fatal("vault still unlocked after discard")
	}
	// Without a stored envelope (an uninitialized vault) there is nothing to discard.
	empty := loadTestVault(testStore(t), newEnvelopeProtector())
	if err := empty.DiscardSystemProtection(ctx); err != nil {
		t.Fatal(err)
	}
}

// foreignEnvelopeProtector rejects envelopes it did not issue, like the Keychain protector does.
type foreignEnvelopeProtector struct{ *envelopeProtector }

func (p foreignEnvelopeProtector) Discard(envelope []byte) error {
	if _, err := p.Unprotect(envelope); err != nil {
		return err
	}
	return p.envelopeProtector.Discard(envelope)
}

func TestDiscardSystemProtectionLeavesAProtectionPasswordVaultAlone(t *testing.T) {
	ctx := context.Background()
	protector := foreignEnvelopeProtector{newEnvelopeProtector()}
	v := loadTestVault(testStore(t), protector)
	if err := v.InitMaster(ctx, "protection-password"); err != nil {
		t.Fatal(err)
	}
	if err := v.DiscardSystemProtection(ctx); err != nil {
		t.Fatalf("discard on a protection-password vault = %v, want nothing to discard", err)
	}
	if len(protector.discarded) != 0 {
		t.Fatalf("discarded = %v", protector.discarded)
	}
	if v.Status().Unlocked {
		t.Fatal("vault still unlocked after discard")
	}
}
