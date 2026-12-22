//go:build ios && cgo

package netproxy

/*
#cgo LDFLAGS: -framework CFNetwork -framework CoreFoundation
#include <CFNetwork/CFNetwork.h>

// nexterm_http_proxy copies the host of the enabled HTTP proxy and returns its port, or 0 when there is none.
static int nexterm_http_proxy(char *host, int size) {
	CFDictionaryRef settings = CFNetworkCopySystemProxySettings();
	if (settings == NULL) return 0;
	int enabled = 0, port = 0;
	CFTypeRef value = CFDictionaryGetValue(settings, kCFNetworkProxiesHTTPEnable);
	if (value != NULL && CFGetTypeID(value) == CFNumberGetTypeID()) CFNumberGetValue((CFNumberRef)value, kCFNumberIntType, &enabled);
	value = CFDictionaryGetValue(settings, kCFNetworkProxiesHTTPPort);
	if (value != NULL && CFGetTypeID(value) == CFNumberGetTypeID()) CFNumberGetValue((CFNumberRef)value, kCFNumberIntType, &port);
	value = CFDictionaryGetValue(settings, kCFNetworkProxiesHTTPProxy);
	if (!enabled || value == NULL || CFGetTypeID(value) != CFStringGetTypeID() ||
		!CFStringGetCString((CFStringRef)value, host, size, kCFStringEncodingUTF8)) port = 0;
	CFRelease(settings);
	return port;
}
*/
import "C"

import "golang.org/x/net/http/httpproxy"

// systemConfig reads the manual proxy of the current network. iOS has one for HTTP and HTTPS alike; a proxy
// configuration script is not evaluated.
func systemConfig() httpproxy.Config {
	var host [256]C.char
	port := int(C.nexterm_http_proxy(&host[0], C.int(len(host))))
	return manualSystemConfig(C.GoString(&host[0]), port)
}
