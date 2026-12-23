package production

import (
	"context"
	"testing"

	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/qrscan"
)

type fakeQRScan struct {
	labels qrscan.Labels
	result qrscan.Result
}

func (f *fakeQRScan) Scan(_ context.Context, labels qrscan.Labels) qrscan.Result {
	f.labels = labels
	return f.result
}
func (f *fakeQRScan) OpenSettings() bool { return true }

func TestQRScanCommandsPassLabelsAndResult(t *testing.T) {
	backend := &fakeQRScan{result: qrscan.Result{Kind: qrscan.KindScanned, Text: "code"}}
	dispatcher := ipc.NewDispatcher()
	if err := registerQRScanCommands(dispatcher, backend); err != nil {
		t.Fatal(err)
	}
	var result qrscan.Result
	requireStoreTestResponse(t, dispatchStoreTest(dispatcher, "qr_scan", `{"hint":"h","cancel":"c","unavailable":"u"}`), &result)
	if result != backend.result {
		t.Fatalf("result kind = %q", result.Kind)
	}
	if want := (qrscan.Labels{Hint: "h", Cancel: "c", Unavailable: "u"}); backend.labels != want {
		t.Fatalf("labels = %+v", backend.labels)
	}
	var opened bool
	requireStoreTestResponse(t, dispatchStoreTest(dispatcher, "qr_open_settings", `null`), &opened)
	if !opened {
		t.Fatal("the settings did not open")
	}
}

func TestQRScanIsUnsupportedOutsideMobile(t *testing.T) {
	dispatcher := ipc.NewDispatcher()
	if err := registerQRScanCommands(dispatcher, platformQRScan{}); err != nil {
		t.Fatal(err)
	}
	var result qrscan.Result
	requireStoreTestResponse(t, dispatchStoreTest(dispatcher, "qr_scan", `{}`), &result)
	if result != (qrscan.Result{Kind: qrscan.KindUnsupported}) {
		t.Fatalf("result kind = %q", result.Kind)
	}
}
