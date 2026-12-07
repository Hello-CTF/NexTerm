package production

import (
	"context"
	"errors"
	"fmt"

	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/store"
	syncservice "github.com/Hello-CTF/NexTerm/internal/sync"
	"github.com/Hello-CTF/NexTerm/internal/transcriptshare"
)

// Transcript share links from the desktop: the replay is built from the local transcript (output and resize only,
// never keyboard input), compressed, encrypted with a fresh key and uploaded to the account's server, which returns
// a time-limited public link. The key is appended as the URL fragment here and never sent to the server.

const transcriptSharePageBytes = 1 << 20

type transcriptShareRemote interface {
	CreateTranscriptLink(ctx context.Context, transcriptID, label string, ttlMS int64, envelope []byte) (*syncservice.RemoteTranscriptLinkCreate, error)
	ListTranscriptLinks(ctx context.Context, transcriptID string) (*syncservice.RemoteTranscriptLinks, error)
	RevokeTranscriptLink(ctx context.Context, id string) (syncservice.RemoteOK, error)
	ServerBaseURL(ctx context.Context) (string, error)
}

type transcriptShareSource interface {
	TranscriptGet(ctx context.Context, id string) (store.TranscriptRow, error)
	TranscriptChunks(ctx context.Context, transcriptID string, afterSeq int64, maxBytes int) ([]store.TranscriptChunkRow, error)
}

type transcriptShareCreateRequest struct {
	TranscriptID string `json:"transcriptId"`
	TTLMS        int64  `json:"ttlMs"`
}

type transcriptShareListRequest struct {
	TranscriptID string `json:"transcriptId"`
}

// transcriptShareCreateResult is the created link and its public URL, which carries the token and the key; neither
// is kept anywhere else.
type transcriptShareCreateResult struct {
	syncservice.RemoteTranscriptLink
	URL string `json:"url"`
}

var errTranscriptShareTooLarge = ipc.NewError(ipc.CodeBadParam, fmt.Sprintf("回放内容加密后超过 %d MiB 上限，无法分享", transcriptshare.MaxEnvelopeBytes>>20))

func registerTranscriptShareCommands(dispatcher *ipc.Dispatcher, remote transcriptShareRemote, source transcriptShareSource) error {
	registrations := []func() error{
		func() error {
			return ipc.RegisterNested(dispatcher, "remote_share_transcript_create", func(ctx context.Context, _ *ipc.Call, input transcriptShareCreateRequest) (*transcriptShareCreateResult, error) {
				return createTranscriptShare(ctx, remote, source, input)
			})
		},
		func() error {
			return ipc.RegisterNested(dispatcher, "remote_share_transcript_list", func(ctx context.Context, _ *ipc.Call, input transcriptShareListRequest) (*syncservice.RemoteTranscriptLinks, error) {
				return remote.ListTranscriptLinks(ctx, input.TranscriptID)
			})
		},
		func() error {
			return ipc.RegisterNested(dispatcher, "remote_share_transcript_revoke", func(ctx context.Context, _ *ipc.Call, input remoteIDRequest) (syncservice.RemoteOK, error) {
				if input.ID == "" {
					return syncservice.RemoteOK{}, ipc.NewError(ipc.CodeBadParam, "id 不能为空")
				}
				return remote.RevokeTranscriptLink(ctx, input.ID)
			})
		},
	}
	for _, register := range registrations {
		if err := register(); err != nil {
			return err
		}
	}
	return nil
}

func createTranscriptShare(ctx context.Context, remote transcriptShareRemote, source transcriptShareSource, input transcriptShareCreateRequest) (*transcriptShareCreateResult, error) {
	if err := store.EnsureID(input.TranscriptID); err != nil {
		return nil, err
	}
	row, err := source.TranscriptGet(ctx, input.TranscriptID)
	if err != nil {
		return nil, err
	}
	switch {
	case row.EndedAt == nil:
		return nil, ipc.BadParam(errors.New("记录结束后才能分享"))
	case !row.SyncOptIn:
		return nil, ipc.BadParam(errors.New("开启该记录的同步后才能分享"))
	case row.ContentOmitted:
		return nil, ipc.BadParam(errors.New("该记录只同步了元数据，没有可分享的内容"))
	}
	base, err := remote.ServerBaseURL(ctx)
	if err != nil {
		return nil, err
	}
	envelope, key, err := buildTranscriptShareEnvelope(ctx, source, row)
	if err != nil {
		return nil, err
	}
	link, err := remote.CreateTranscriptLink(ctx, row.ID, "", input.TTLMS, envelope)
	if err != nil {
		return nil, err
	}
	return &transcriptShareCreateResult{
		RemoteTranscriptLink: link.RemoteTranscriptLink,
		URL:                  base + "/share/replay/" + link.Token + "#" + transcriptshare.EncodeKey(key),
	}, nil
}

// buildTranscriptShareEnvelope reads the transcript page by page into an encrypted replay envelope under a fresh key.
func buildTranscriptShareEnvelope(ctx context.Context, source transcriptShareSource, row store.TranscriptRow) ([]byte, []byte, error) {
	meta := transcriptshare.Meta{Title: row.TabTitle, Host: row.AssetName, StartedAt: row.StartedAt}
	if row.EndedAt != nil {
		meta.EndedAt = *row.EndedAt
	}
	writer := transcriptshare.NewPayloadWriter(meta)
	afterSeq := int64(0)
	for {
		chunks, err := source.TranscriptChunks(ctx, row.ID, afterSeq, transcriptSharePageBytes)
		if err != nil {
			return nil, nil, err
		}
		if len(chunks) == 0 {
			break
		}
		for _, chunk := range chunks {
			if err := writer.Add(uint8(chunk.Kind), chunk.TS, chunk.Data); err != nil {
				return nil, nil, transcriptShareBuildError(err)
			}
		}
		afterSeq = chunks[len(chunks)-1].Seq + 1
		if afterSeq >= row.Chunks {
			break
		}
	}
	compressed, err := writer.Close()
	if err != nil {
		return nil, nil, transcriptShareBuildError(err)
	}
	key, err := transcriptshare.NewKey()
	if err != nil {
		return nil, nil, ipc.WrapError(ipc.CodeCrypto, "加密错误: 随机密钥生成失败", err)
	}
	envelope, err := transcriptshare.Encrypt(key, compressed)
	if err != nil {
		return nil, nil, transcriptShareBuildError(err)
	}
	return envelope, key, nil
}

func transcriptShareBuildError(err error) error {
	if errors.Is(err, transcriptshare.ErrTooLarge) {
		return errTranscriptShareTooLarge
	}
	return ipc.WrapError(ipc.CodeInternal, "无法生成分享内容", err)
}
