package sync

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Hello-CTF/NexTerm/internal/deviceproto"
	"github.com/Hello-CTF/NexTerm/internal/wscompress"
)

// A raw bridge that goes away without a close frame is a disconnect for the operation on it: the session layer
// maps io.ErrUnexpectedEOF to the disconnected code and any unknown error to an internal one.
func TestDeviceBridgeEndIsADisconnect(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := wscompress.Upgrade(w, r, wscompress.ForBridge(r.URL.Query().Get("purpose")), nil)
		if err != nil {
			t.Error(err)
			return
		}
		_, _, _ = conn.Read(r.Context())
		_ = conn.CloseNow()
	}))
	defer server.Close()
	client := &remoteClient{base: server.URL}
	for _, purpose := range []string{"file", "forward"} {
		conn, err := client.dialDeviceBridge(context.Background(), "device-1", purpose)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := deviceproto.NewClient(conn).Stat(context.Background(), "/x"); !errors.Is(err, io.ErrUnexpectedEOF) {
			t.Errorf("purpose %q: err = %v, want io.ErrUnexpectedEOF", purpose, err)
		}
		_ = conn.Close()
	}
}
