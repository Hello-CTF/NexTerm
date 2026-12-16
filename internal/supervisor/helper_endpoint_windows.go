//go:build windows

package supervisor

import (
	"path/filepath"
	"strings"
)

const pipePrefix = `\\.\pipe\`

func helperEndpoint(stateDir string) (string, error) {
	return helperEndpointVersion(stateDir, ProtocolVersion)
}

// helperEndpoints lists the endpoints of the helper of version: one named
// pipe, which exists while the helper serves it.
func helperEndpoints(stateDir string, version int) ([]string, error) {
	endpoint, err := helperEndpointVersion(stateDir, version)
	if err != nil {
		return nil, err
	}
	return []string{endpoint}, nil
}

// helperEndpointVersion names the pipe of a helper speaking protocol version;
// helpers of different versions never share an endpoint.
func helperEndpointVersion(stateDir string, version int) (string, error) {
	return pipeEndpointName(stateDir, version)
}

func endpointPath(path string) string {
	if strings.HasPrefix(path, pipePrefix) {
		return path
	}
	if absolute, err := filepath.Abs(path); err == nil {
		return absolute
	}
	return path
}

// checkEndpointDirOwner has nothing to check: pipes have no directory.
func checkEndpointDirOwner(string) error { return nil }
