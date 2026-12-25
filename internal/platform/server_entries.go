package platform

import (
	"crypto/sha256"
	"fmt"
	"slices"
	"strings"
)

// HostKeyDir is the entry of a server's data directory with one file per account: a copy of the host keys the account
// trusts, with the names of its hosts.
const HostKeyDir = "known_hosts"

// HostKeyFile is the name of the file of an account in HostKeyDir. It does not show the account.
func HostKeyFile(ownerID string) string {
	return fmt.Sprintf("u-%x.json", sha256.Sum256([]byte(ownerID)))
}

// serverDataEntries are the entries a server creates directly in its data directory, apart from LocalDataEntries.
var serverDataEntries = []string{HostKeyDir, "files", "blobs", "transcript-shares", "fleet", "master.key", "totp.key", "relay-quic.key",
	LocalResetMarkerName, DesktopLockName, "lost+found"}

// IsServerDataEntry reports whether NexTerm knows an entry of a server's data directory. What an account has in there is
// listed by the code that deletes accounts or shows an account its data; any other entry could belong to anybody.
func IsServerDataEntry(name string) bool {
	return slices.Contains(serverDataEntries, name) || slices.Contains(LocalDataEntries, name) || isAtomicWriteLeftover(name) ||
		slices.ContainsFunc(serverDataEntries, func(entry string) bool { return strings.HasPrefix(name, "."+entry+"-") })
}
