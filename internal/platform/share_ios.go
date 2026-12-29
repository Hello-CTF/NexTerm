//go:build ios

package platform

/*
#cgo CFLAGS: -x objective-c -fmodules -fobjc-arc
#cgo LDFLAGS: -framework Foundation -framework UIKit
#include <stdlib.h>
#include "share_ios.h"
*/
import "C"

import "unsafe"

// ShareFile opens the iOS share sheet (UIActivityViewController) for a regular file inside the app download directory.
func ShareFile(path string) bool {
	resolved, err := ValidateMobileDownloadFile(path)
	if err != nil {
		return false
	}
	cpath := C.CString(resolved)
	defer C.free(unsafe.Pointer(cpath))
	return bool(C.nx_share_file(cpath))
}
