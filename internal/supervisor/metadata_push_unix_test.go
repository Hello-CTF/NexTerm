//go:build unix

package supervisor

import (
	"context"
	"testing"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/ids"
	"github.com/Hello-CTF/NexTerm/internal/transport/base"
)

func waitPushedMetadata(t *testing.T, stream *Stream, wantRev uint64) base.DurableMetadataUpdate {
	t.Helper()
	deadline := time.After(testReadTimeout)
	for {
		if got, ok := stream.PushedMetadata(); ok && got.MetadataRevision >= wantRev {
			return got
		}
		select {
		case <-stream.MetadataUpdates():
		case <-deadline:
			got, ok := stream.PushedMetadata()
			t.Fatalf("pushed metadata = %+v (%t), want revision >= %d", got, ok, wantRev)
		}
	}
}

func TestMetadataPushReachesAttachedClients(t *testing.T) {
	supervisor := testSupervisor(t)
	server := testServer(t, supervisor)
	session := testScriptSession(t, supervisor, `sleep 30`)

	clientA := testClient(t, server)
	clientB := testClient(t, server)
	streamA, err := clientA.Attach(context.Background(), session.ID(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = streamA.Close() }()
	streamB, err := clientB.Attach(context.Background(), session.ID(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = streamB.Close() }()

	legacy := rawHello(t, supervisor, server, false)
	rawAttachSession(t, legacy, attachMsg{ID: session.ID()})

	incarnation := session.Identity().Incarnation
	info, err := clientA.Rename(context.Background(), RenameRequest{
		ID:                       session.ID(),
		Incarnation:              incarnation,
		RequestID:                ids.New(),
		ExpectedMetadataRevision: 0,
		Title:                    "deploy",
		TitleChangedAt:           5_000,
	})
	if err != nil {
		t.Fatal(err)
	}
	if info.Title != "deploy" || info.MetadataRevision != 1 || info.TitleChangedAt != 5_000 {
		t.Fatalf("rename info = %+v", info)
	}
	for _, stream := range []*Stream{streamA, streamB} {
		got := waitPushedMetadata(t, stream, 1)
		if got.Title != "deploy" || got.MetadataRevision != 1 || got.TitleChangedAt != 5_000 {
			t.Fatalf("pushed metadata = %+v, want deploy rev 1 at 5000", got)
		}
	}

	// A skewed client clock older than the previous TitleChangedAt must advance monotonically.
	info, err = clientB.Rename(context.Background(), RenameRequest{
		ID:                       session.ID(),
		Incarnation:              incarnation,
		RequestID:                ids.New(),
		ExpectedMetadataRevision: 1,
		Title:                    "skewed-newer",
		TitleChangedAt:           1_000,
	})
	if err != nil {
		t.Fatal(err)
	}
	if info.Title != "skewed-newer" || info.MetadataRevision != 2 || info.TitleChangedAt != 5_001 {
		t.Fatalf("monotonic rename info = %+v, want TitleChangedAt 5001", info)
	}
	for _, stream := range []*Stream{streamA, streamB} {
		got := waitPushedMetadata(t, stream, 2)
		if got.Title != "skewed-newer" || got.MetadataRevision != 2 || got.TitleChangedAt != 5_001 {
			t.Fatalf("pushed skewed metadata = %+v, want skewed-newer rev 2 at 5001", got)
		}
	}

	// Clearing the title also pushes with a monotonically advancing TitleChangedAt.
	info, err = clientA.Rename(context.Background(), RenameRequest{
		ID:                       session.ID(),
		Incarnation:              incarnation,
		RequestID:                ids.New(),
		ExpectedMetadataRevision: 2,
		Title:                    "",
		TitleChangedAt:           0,
	})
	if err != nil {
		t.Fatal(err)
	}
	if info.Title != "" || info.MetadataRevision != 3 || info.TitleChangedAt != 5_002 {
		t.Fatalf("clear rename info = %+v, want empty title rev 3 at 5002", info)
	}
	for _, stream := range []*Stream{streamA, streamB} {
		got := waitPushedMetadata(t, stream, 3)
		if got.Title != "" || got.MetadataRevision != 3 || got.TitleChangedAt != 5_002 {
			t.Fatalf("pushed clear metadata = %+v, want empty title rev 3 at 5002", got)
		}
	}

	// Legacy connection without MetadataPush must never receive frameMetadata.
	payload, err := marshalFrame(frameGetVersions, struct{}{})
	if err != nil {
		t.Fatal(err)
	}
	if err := writeFrame(legacy, frameGetVersions, payload); err != nil {
		t.Fatal(err)
	}
	for {
		kind, _, err := readFrame(legacy)
		if err != nil {
			t.Fatal(err)
		}
		if kind == frameMetadata {
			t.Fatal("a connection that did not ask for metadata pushes received one")
		}
		if kind == frameVersions || kind == frameError {
			break
		}
	}
}
