package sync

import (
	"cmp"
	"context"
	"net/http"

	"github.com/Hello-CTF/NexTerm/internal/account"
	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/msg"
)

// e2eeSupportHeader tells the server at sign-in that this client supports end-to-end encrypted accounts.
const e2eeSupportHeader = "X-NexTerm-E2EE"

// encryptedMode reads the account mode of a server answer; ordinary accounts send none.
func encryptedMode(mode string) bool {
	return account.E2EEMode(cmp.Or(mode, string(account.E2EEOrdinary))).Encrypted()
}

// accountMode is the mode the last session answer named.
func (c *remoteClient) accountMode() string {
	c.authMu.RLock()
	defer c.authMu.RUnlock()
	return c.mode
}

func (c *remoteClient) accountID() string {
	c.authMu.RLock()
	defer c.authMu.RUnlock()
	return c.userID
}

// e2eeRefusal is an answer that a server also gives when it does not treat the account as encrypted.
type e2eeRefusal struct{ error }

func (r *e2eeRefusal) Unwrap() error { return r.error }

func (r *E2EEStateResponse) e2eeProtocol() int  { return r.Protocol }
func (r *E2EEIDsResponse) e2eeProtocol() int    { return r.Protocol }
func (r *E2EEPullResponse) e2eeProtocol() int   { return r.Protocol }
func (r *E2EECommitResponse) e2eeProtocol() int { return r.Protocol }
func (r *E2EEWaitResponse) e2eeProtocol() int   { return r.Protocol }

// missingRoute reports the answer of a server that does not know a route: it names no error of its own. A server up to 2.0
// answers 405 when it serves the web page and 404 otherwise. A proxy can answer the same, so this alone never decides
// that an account is ordinary; see encryptedAccount.refused.
func missingRoute(status int, rpcErr *ipc.Error) bool {
	return rpcErr == nil && (status == http.StatusNotFound || status == http.StatusMethodNotAllowed)
}

// e2eePost sends one /sync/e2ee request. A changed server is errHeadMismatch, as in the ordinary protocol.
func e2eePost(ctx context.Context, c *remoteClient, action string, payload any, out interface{ e2eeProtocol() int }) error {
	status, rpcErr, err := c.post(ctx, e2eePathPrefix+action, payload, out, action == "commit" || action == "session")
	if err != nil {
		return err
	}
	if missingRoute(status, rpcErr) {
		return &e2eeRefusal{remoteStatusError(status, rpcErr)}
	}
	switch status {
	case http.StatusOK:
		if got := out.e2eeProtocol(); got != E2EEProtocolVersion {
			return ipc.NewError(ipc.CodeUnsupported, msg.Sprintf(
				"Encrypted sync protocol mismatch: this device uses protocol %d and the server supports protocol %d. Install the same NexTerm version on both.",
				E2EEProtocolVersion, got))
		}
		return nil
	case http.StatusUnauthorized:
		return errSessionExpired
	case http.StatusConflict:
		return errHeadMismatch
	case http.StatusForbidden, http.StatusNotFound:
		return &e2eeRefusal{remoteStatusError(status, rpcErr)}
	default:
		return remoteStatusError(status, rpcErr)
	}
}
