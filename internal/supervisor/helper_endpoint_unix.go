//go:build unix

package supervisor

import (
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"

	"github.com/Hello-CTF/NexTerm/internal/platform"
)

// helperEndpoint is the temp-directory socket of this protocol's helper,
// which every release has used; helperEndpoints lists the stable one first.
func helperEndpoint(stateDir string) (string, error) {
	return helperEndpointVersion(stateDir, ProtocolVersion)
}

// stableEndpointMax keeps the stable socket path below the sun_path limit
// (104 bytes on macOS and the BSDs, 108 on Linux).
const stableEndpointMax = 100

// stableHelperEndpoint is the socket inside the private state directory. It
// depends on the state directory only, so every program of the user finds it
// whatever its TMPDIR, and no temp cleaner removes it. ok is false when the
// path is too long for a socket.
func stableHelperEndpoint(stateDir string, version int) (string, bool) {
	path := filepath.Join(stateDir, fmt.Sprintf("v%d.sock", version))
	return path, len(path) <= stableEndpointMax
}

// helperEndpoints lists where the helper of version listens and where clients
// dial it, in order: the stable socket in the state directory, then the
// temp-directory socket that older releases dial. Helpers of older protocols
// listen only in the temp directory.
func helperEndpoints(stateDir string, version int) ([]string, error) {
	legacy, err := helperEndpointVersion(stateDir, version)
	if err != nil {
		return nil, err
	}
	if version != ProtocolVersion {
		return []string{legacy}, nil
	}
	if stable, ok := stableHelperEndpoint(stateDir, version); ok {
		return []string{stable, legacy}, nil
	}
	return []string{legacy}, nil
}

// helperEndpointVersion names the socket of a helper speaking protocol
// version; helpers of different versions never share an endpoint.
func helperEndpointVersion(stateDir string, version int) (string, error) {
	sum := sha256.Sum256([]byte(fmt.Sprintf("%d:%s", os.Geteuid(), stateDir)))
	return filepath.Join(platform.TempDir(), fmt.Sprintf("nexterm-sup-%x", sum[:8]), fmt.Sprintf("supervisor-v%d.sock", version)), nil
}

func endpointPath(path string) string {
	if absolute, err := filepath.Abs(path); err == nil {
		return absolute
	}
	return path
}
