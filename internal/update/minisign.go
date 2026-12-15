package update

import (
	"github.com/Hello-CTF/NexTerm/internal/msg"
	"github.com/Hello-CTF/NexTerm/internal/releasesig"
)

func (m *Manager) minisignTrust() (releasesig.PublicKey, bool, error) {
	encoded := m.MinisignPublicKey
	if encoded == "" {
		encoded = releasesig.EmbeddedPublicKey
	}
	if encoded == "" {
		if m.RequireSignedChecksums {
			return releasesig.PublicKey{}, false, msg.Errorf("Release signature verification is enabled, but no trusted minisign public key is configured")
		}
		return releasesig.PublicKey{}, false, nil
	}
	key, err := releasesig.ParsePublicKey(encoded)
	if err != nil {
		return releasesig.PublicKey{}, false, msg.Errorf("The trusted minisign public key is invalid: %w", err)
	}
	return key, true, nil
}

// unsignedInstallBlocker refuses installing from a build without a trusted key. Release builds always embed one
// (the release workflow fails without it), so only a development build lands here; it still reports the newer
// release and its download link, but a package that only matches an unsigned checksum is never installed.
func (m *Manager) unsignedInstallBlocker() string {
	if _, required, err := m.minisignTrust(); err == nil && !required {
		return msg.T("This build does not embed a release signing public key, so update signatures cannot be verified and updates cannot be installed in the app. Download the new installer and install it manually")
	}
	return ""
}
