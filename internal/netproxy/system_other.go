//go:build !darwin || (ios && !cgo)

package netproxy

import "golang.org/x/net/http/httpproxy"

// systemConfig reads no system setting outside macOS and iOS: the proxy comes from
// the environment only.
func systemConfig() httpproxy.Config { return httpproxy.Config{} }
