package sync

import (
	"bytes"
	"context"
	"net/http"
	"net/url"
	"strconv"

	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/msg"
)

// Transcript share links (internal/server/transcript_share_http.go): the desktop uploads an encrypted replay of a
// terminal history and the server returns a time-limited public link. The key never leaves the desktop.

type RemoteTranscriptLink struct {
	ID             string `json:"id"`
	OwnerID        string `json:"owner_id"`
	TranscriptID   string `json:"transcript_id"`
	Label          string `json:"label,omitempty"`
	Size           int64  `json:"size"`
	CreatedAt      int64  `json:"created_at"`
	ExpiresAt      int64  `json:"expires_at"`
	RevokedAt      int64  `json:"revoked_at,omitempty"`
	LastAccessedAt int64  `json:"last_accessed_at,omitempty"`
}

type RemoteTranscriptLinks struct {
	Links []RemoteTranscriptLink `json:"links"`
}

// RemoteTranscriptLinkCreate is the create response, the only one carrying the token.
type RemoteTranscriptLinkCreate struct {
	RemoteTranscriptLink
	Token string `json:"token"`
}

// errTranscriptShareUnsupported explains a 404 from a server without the routes: one that runs sync-only or has no
// data directory.
var errTranscriptShareUnsupported = ipc.NewError(ipc.CodeUnsupported, msg.T("The connected server does not support terminal history sharing. Make sure it is not in sync-only mode."))

func transcriptShareError(status int, rpcErr *ipc.Error) error {
	if rpcErr == nil && (status == http.StatusNotFound || status == http.StatusMethodNotAllowed) {
		return errTranscriptShareUnsupported
	}
	return remoteAPIError(status, rpcErr)
}

func (c *remoteClient) CreateTranscriptLink(ctx context.Context, transcriptID, label string, ttlMS int64, envelope []byte) (*RemoteTranscriptLinkCreate, error) {
	values := url.Values{"transcript_id": {transcriptID}, "ttl_ms": {strconv.FormatInt(ttlMS, 10)}}
	if label != "" {
		values.Set("label", label)
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, c.base+"/share/transcripts?"+values.Encode(), bytes.NewReader(envelope))
	if err != nil {
		return nil, ipc.WrapError(ipc.CodeBadParam, msg.T("The sync link is invalid"), err)
	}
	request.Header.Set("Content-Type", "application/octet-stream")
	request.Header.Set("Accept", "application/json")
	var view RemoteTranscriptLinkCreate
	status, rpcErr, err := c.do(request, &view, true)
	if err != nil {
		return nil, err
	}
	switch status {
	case http.StatusOK:
		return &view, nil
	case http.StatusUnauthorized:
		return nil, errSessionExpired
	default:
		return nil, transcriptShareError(status, rpcErr)
	}
}

func (c *remoteClient) ListTranscriptLinks(ctx context.Context, transcriptID string) (*RemoteTranscriptLinks, error) {
	path := "/share/transcripts"
	if transcriptID != "" {
		path += "?" + url.Values{"transcript_id": {transcriptID}}.Encode()
	}
	var view RemoteTranscriptLinks
	status, rpcErr, err := c.request(ctx, http.MethodGet, path, nil, &view)
	if err != nil {
		return nil, err
	}
	switch status {
	case http.StatusOK:
		return &view, nil
	case http.StatusUnauthorized:
		return nil, errSessionExpired
	default:
		return nil, transcriptShareError(status, rpcErr)
	}
}

func (c *remoteClient) RevokeTranscriptLink(ctx context.Context, id string) error {
	return c.api(ctx, http.MethodPost, "/share/transcripts/"+url.PathEscape(id)+"/revoke", nil, nil)
}

func (p *RemoteProxy) CreateTranscriptLink(ctx context.Context, transcriptID, label string, ttlMS int64, envelope []byte) (*RemoteTranscriptLinkCreate, error) {
	return remoteGet(ctx, p, func(ctx context.Context, client *remoteClient) (*RemoteTranscriptLinkCreate, error) {
		return client.CreateTranscriptLink(ctx, transcriptID, label, ttlMS, envelope)
	})
}

func (p *RemoteProxy) ListTranscriptLinks(ctx context.Context, transcriptID string) (*RemoteTranscriptLinks, error) {
	return remoteGet(ctx, p, func(ctx context.Context, client *remoteClient) (*RemoteTranscriptLinks, error) {
		return client.ListTranscriptLinks(ctx, transcriptID)
	})
}

func (p *RemoteProxy) RevokeTranscriptLink(ctx context.Context, id string) (RemoteOK, error) {
	err := p.call(ctx, func(ctx context.Context, client *remoteClient) error {
		return client.RevokeTranscriptLink(ctx, id)
	})
	return RemoteOK{OK: err == nil}, err
}
