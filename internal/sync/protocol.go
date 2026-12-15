package sync

import (
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/msg"
)

// ProtocolVersion 4: the 2.0.0 object protocol. 2.0.0 drops every compatibility path for older peers (the
// receive-only runbook template kind, whole-device AI grant rules), so peers before 2.0.0 are rejected on every
// request instead of being merged with relaxed rules.
//
// Version policy: client and server must match exactly (there is no range negotiation), so this number changes
// only for a breaking change of the object wire format or of the semantics peers rely on when merging. Additive,
// backward-compatible changes (new optional fields, new object kinds that older peers skip) keep the version.
const ProtocolVersion = 4

// protocolHeader advertises the server's sync protocol on every /sync/v2 response, success or failure, so a
// client can tell an outdated server from an outdated client when a request is rejected.
const protocolHeader = "X-NexTerm-Sync-Protocol"

// errProtocolIncompatible classifies a rejected protocol handshake on either side.
var errProtocolIncompatible = errors.New("sync protocol incompatible")

// protocolMismatchError is the server-side rejection of a request carrying another protocol version.
func protocolMismatchError(got int) error {
	if got < ProtocolVersion {
		return ipc.WrapError(ipc.CodeUnsupported, msg.Sprintf(
			"Incompatible sync protocol: this device uses sync protocol %d and the server requires protocol %d. Since NexTerm 2.0.0, sync with devices older than 2.0.0 is no longer supported, and both the server and this device must run 2.0.0 or later. Upgrade this device and sync again.",
			got, ProtocolVersion), errProtocolIncompatible)
	}
	return ipc.WrapError(ipc.CodeUnsupported, msg.Sprintf(
		"Sync protocol mismatch: this device uses sync protocol %d, and the server supports only protocol %d. Upgrade the server to the same or a newer NexTerm version than this device before syncing",
		got, ProtocolVersion), errProtocolIncompatible)
}

// remoteProtocolError maps a rejected sync request to a user-visible incompatibility error. The server's
// advertised protocol comes from protocolHeader; servers older than 1.3.0 do not send it. It returns nil when
// the server advertises this device's protocol: the rejection is then not a version mismatch, and the caller
// reports the server's own error message.
func remoteProtocolError(header http.Header) error {
	advertised := strings.TrimSpace(header.Get(protocolHeader))
	server, err := strconv.Atoi(advertised)
	if advertised != "" && err == nil && server == ProtocolVersion {
		return nil
	}
	if advertised == "" || err != nil || server < ProtocolVersion {
		version := msg.T("versions before 1.3.0")
		if advertised != "" && err == nil {
			version = msg.Sprintf("Sync protocol %d", server)
		}
		return ipc.WrapError(ipc.CodeUnsupported, msg.Sprintf(
			"Incompatible sync protocol: the server is %s and this device uses sync protocol %d. Since NexTerm 2.0.0, sync with servers or devices older than 2.0.0 is no longer supported, and both the server and this device must run 2.0.0 or later. Upgrade the server and sync again.",
			version, ProtocolVersion), errProtocolIncompatible)
	}
	return ipc.WrapError(ipc.CodeUnsupported, msg.Sprintf(
		"Sync protocol mismatch: the server uses sync protocol %d, and this device uses protocol %d. Upgrade this device to the same NexTerm version as the server before syncing",
		server, ProtocolVersion), errProtocolIncompatible)
}

// responseProtocolError rejects a successful response that reports another protocol version.
func responseProtocolError(got int) error {
	if got == ProtocolVersion {
		return nil
	}
	header := http.Header{}
	header.Set(protocolHeader, strconv.Itoa(got))
	return remoteProtocolError(header)
}
