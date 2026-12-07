package production

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/Hello-CTF/NexTerm/internal/ids"
	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/store"
	syncservice "github.com/Hello-CTF/NexTerm/internal/sync"
	"github.com/Hello-CTF/NexTerm/internal/transcriptshare"
)

type fakeTranscriptShareSource struct {
	row    store.TranscriptRow
	chunks []store.TranscriptChunkRow
}

func (f *fakeTranscriptShareSource) TranscriptGet(_ context.Context, id string) (store.TranscriptRow, error) {
	if id != f.row.ID {
		return store.TranscriptRow{}, ipc.NewError(ipc.CodeNotFound, "missing")
	}
	return f.row, nil
}

// TranscriptChunks returns one chunk per page so the paging loop is exercised.
func (f *fakeTranscriptShareSource) TranscriptChunks(_ context.Context, _ string, afterSeq int64, _ int) ([]store.TranscriptChunkRow, error) {
	for _, chunk := range f.chunks {
		if chunk.Seq >= afterSeq {
			return []store.TranscriptChunkRow{chunk}, nil
		}
	}
	return nil, nil
}

type fakeTranscriptShareRemote struct {
	envelope     []byte
	transcriptID string
	ttlMS        int64
}

func (f *fakeTranscriptShareRemote) CreateTranscriptLink(_ context.Context, transcriptID, _ string, ttlMS int64, envelope []byte) (*syncservice.RemoteTranscriptLinkCreate, error) {
	f.envelope, f.transcriptID, f.ttlMS = envelope, transcriptID, ttlMS
	return &syncservice.RemoteTranscriptLinkCreate{
		RemoteTranscriptLink: syncservice.RemoteTranscriptLink{ID: "link-1", TranscriptID: transcriptID, ExpiresAt: 42},
		Token:                "tok",
	}, nil
}

func (f *fakeTranscriptShareRemote) ListTranscriptLinks(context.Context, string) (*syncservice.RemoteTranscriptLinks, error) {
	return &syncservice.RemoteTranscriptLinks{}, nil
}

func (f *fakeTranscriptShareRemote) RevokeTranscriptLink(context.Context, string) (syncservice.RemoteOK, error) {
	return syncservice.RemoteOK{OK: true}, nil
}

func (f *fakeTranscriptShareRemote) ServerBaseURL(context.Context) (string, error) {
	return "https://nexterm.example", nil
}

func shareSource() *fakeTranscriptShareSource {
	ended := int64(1_700_000_005_000)
	id := ids.New()
	return &fakeTranscriptShareSource{
		row: store.TranscriptRow{ID: id, AssetName: "web-1", TabTitle: "deploy", StartedAt: 1_700_000_000_000, EndedAt: &ended, SyncOptIn: true, Chunks: 4},
		chunks: []store.TranscriptChunkRow{
			{TranscriptID: id, Seq: 0, TS: 1_700_000_000_000, Kind: store.TranscriptChunkKindResize, Data: []byte(`{"cols":90,"rows":25}`)},
			{TranscriptID: id, Seq: 1, TS: 1_700_000_000_100, Kind: store.TranscriptChunkKindOutput, Data: []byte("$ ")},
			{TranscriptID: id, Seq: 2, TS: 1_700_000_000_200, Kind: store.TranscriptChunkKindInput, Data: []byte("sudo -S true\rp4ssw0rd\r")},
			{TranscriptID: id, Seq: 3, TS: 1_700_000_000_300, Kind: store.TranscriptChunkKindOutput, Data: []byte("ok\r\n")},
		},
	}
}

func TestTranscriptShareCreateEncryptsOutputOnly(t *testing.T) {
	source := shareSource()
	remote := &fakeTranscriptShareRemote{}
	result, err := createTranscriptShare(context.Background(), remote, source, transcriptShareCreateRequest{TranscriptID: source.row.ID, TTLMS: 3_600_000})
	if err != nil {
		t.Fatal(err)
	}
	prefix := "https://nexterm.example/share/replay/tok#"
	if !strings.HasPrefix(result.URL, prefix) || result.ID != "link-1" {
		t.Fatalf("result = %+v", result)
	}
	key, err := transcriptshare.DecodeKey(strings.TrimPrefix(result.URL, prefix))
	if err != nil {
		t.Fatal(err)
	}
	if remote.transcriptID != source.row.ID || remote.ttlMS != 3_600_000 {
		t.Fatalf("upload = %q %d", remote.transcriptID, remote.ttlMS)
	}
	if bytes.Contains(remote.envelope, key) || bytes.Contains(remote.envelope, []byte("p4ssw0rd")) || bytes.Contains(remote.envelope, []byte("ok\r\n")) {
		t.Fatal("upload carries the key or plaintext")
	}
	compressed, err := transcriptshare.Open(key, remote.envelope)
	if err != nil {
		t.Fatal(err)
	}
	meta, records, err := transcriptshare.Decode(compressed)
	if err != nil {
		t.Fatal(err)
	}
	if meta.Title != "deploy" || meta.Host != "web-1" || meta.Cols != 90 || meta.Rows != 25 || meta.EndedAt != 1_700_000_005_000 {
		t.Fatalf("meta = %+v", meta)
	}
	if len(records) != 3 {
		t.Fatalf("records = %d, want 3", len(records))
	}
	for _, record := range records {
		if record.Kind == transcriptshare.KindInput || bytes.Contains(record.Data, []byte("p4ssw0rd")) {
			t.Fatalf("keyboard input in the share: %+v", record)
		}
	}
}

func TestTranscriptShareCreateRequiresSyncedEndedContent(t *testing.T) {
	for name, mutate := range map[string]func(*store.TranscriptRow){
		"active":     func(row *store.TranscriptRow) { row.EndedAt = nil },
		"not synced": func(row *store.TranscriptRow) { row.SyncOptIn = false },
		"omitted":    func(row *store.TranscriptRow) { row.ContentOmitted = true },
	} {
		t.Run(name, func(t *testing.T) {
			source := shareSource()
			mutate(&source.row)
			remote := &fakeTranscriptShareRemote{}
			_, err := createTranscriptShare(context.Background(), remote, source, transcriptShareCreateRequest{TranscriptID: source.row.ID})
			var appErr *ipc.Error
			if !errors.As(err, &appErr) || appErr.Code != ipc.CodeBadParam {
				t.Fatalf("err = %v", err)
			}
			if remote.envelope != nil {
				t.Fatal("refused share was uploaded")
			}
		})
	}
}
