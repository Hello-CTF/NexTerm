package production

import (
	"context"

	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/qrscan"
)

// qrScanBackend isolates the native scanner; tests swap in fakes.
type qrScanBackend interface {
	Scan(ctx context.Context, labels qrscan.Labels) qrscan.Result
	OpenSettings() bool
}

type platformQRScan struct{}

func (platformQRScan) Scan(ctx context.Context, labels qrscan.Labels) qrscan.Result {
	return qrscan.Scan(ctx, labels)
}
func (platformQRScan) OpenSettings() bool { return qrscan.OpenSettings() }

// registerQRScanCommands serves the iPhone and iPad app. Everywhere else the backend answers "unsupported"; Android's
// page reaches its scanner without IPC. The scanned text may be a secret, so no failure is reported as an error.
func registerQRScanCommands(dispatcher *ipc.Dispatcher, backend qrScanBackend) error {
	if err := ipc.Register(dispatcher, "qr_scan", func(ctx context.Context, _ *ipc.Call, labels qrscan.Labels) (qrscan.Result, error) {
		return backend.Scan(ctx, labels), nil
	}); err != nil {
		return err
	}
	return ipc.Register(dispatcher, "qr_open_settings", func(_ context.Context, _ *ipc.Call, _ struct{}) (bool, error) {
		return backend.OpenSettings(), nil
	})
}
