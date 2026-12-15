//go:build !(darwin && !ios) && !(linux && !android)

package production

import (
	"context"

	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/msg"
)

// setClipboardPNG is not needed where the webview writes images itself (WebView2 on Windows).
func setClipboardPNG(context.Context, []byte) error {
	return ipc.NewError(ipc.CodeUnsupported, msg.T("This platform does not support writing clipboard images from the app"))
}
