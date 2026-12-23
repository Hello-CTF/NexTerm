//go:build ios

package qrscan

/*
#cgo CFLAGS: -x objective-c -fmodules -fobjc-arc
#cgo LDFLAGS: -framework Foundation -framework UIKit -framework AVFoundation
#include <stdlib.h>
#include "qrscan_ios.h"
*/
import "C"

import (
	"context"
	"unsafe"
)

var native = &scanner{open: openNative, close: func(id int64) { C.nx_qr_scan_close(C.longlong(id)) }}

// Scan asks for the camera permission when needed, shows the scanner and returns when it has closed.
func Scan(ctx context.Context, labels Labels) Result { return native.scan(ctx, labels) }

// OpenSettings opens the page of this app in the system settings.
func OpenSettings() bool { return bool(C.nx_qr_open_settings()) }

func openNative(id int64, labels Labels) {
	hint, cancel, unavailable := C.CString(labels.Hint), C.CString(labels.Cancel), C.CString(labels.Unavailable)
	defer C.free(unsafe.Pointer(hint))
	defer C.free(unsafe.Pointer(cancel))
	defer C.free(unsafe.Pointer(unavailable))
	C.nx_qr_scan_open(C.longlong(id), hint, cancel, unavailable)
}

//export nextermQRScanFinished
func nextermQRScanFinished(id C.longlong, code C.int, text *C.char) {
	value := ""
	if text != nil {
		value = C.GoString(text)
	}
	native.finish(int64(id), nativeResult(int(code), value))
}
