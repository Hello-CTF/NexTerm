package sync

import (
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/msg"
)

// ProtocolVersion is the current sync object wire protocol version.
//
// Version policy: client and server must match exactly (there is no range negotiation), so this number changes
// only for a breaking change of the object wire format or merge semantics. Additive, backward-compatible changes
// (new optional fields, new object kinds that older peers skip) keep the version.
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
			"Incompatible sync protocol: this device uses protocol %d, server requires %d. Upgrade this device and sync again.",
			got, ProtocolVersion), errProtocolIncompatible)
	}
	return ipc.WrapError(ipc.CodeUnsupported, msg.Sprintf(
		"Sync protocol mismatch: this device uses protocol %d, server supports %d. Upgrade the server and sync again.",
		got, ProtocolVersion), errProtocolIncompatible)
}

// remoteProtocolError maps a rejected sync request to a user-visible incompatibility error. It returns nil when
// the server advertises this device's protocol: the rejection is then not a version mismatch, and the caller
// reports the server's own error message.
func remoteProtocolError(header http.Header) error {
	advertised := strings.TrimSpace(header.Get(protocolHeader))
	server, err := strconv.Atoi(advertised)
	if advertised != "" && err == nil && server == ProtocolVersion {
		return nil
	}
	if advertised == "" || err != nil {
		return ipc.WrapError(ipc.CodeUnsupported, msg.Sprintf(
			"Incompatible sync protocol: server is too old (this device requires protocol %d). Upgrade the server and sync again.",
			ProtocolVersion), errProtocolIncompatible)
	}
	if server < ProtocolVersion {
		return ipc.WrapError(ipc.CodeUnsupported, msg.Sprintf(
			"Incompatible sync protocol: server uses protocol %d, this device requires %d. Upgrade the server and sync again.",
			server, ProtocolVersion), errProtocolIncompatible)
	}
	return ipc.WrapError(ipc.CodeUnsupported, msg.Sprintf(
		"Sync protocol mismatch: server uses protocol %d, this device uses %d. Upgrade this device and sync again.",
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
