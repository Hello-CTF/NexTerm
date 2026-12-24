package server

import (
	"mime"
	"net/http"
	"strconv"
	"strings"

	"github.com/klauspost/compress/gzhttp"
)

// compressMinBytes is the smallest response worth compressing: below it the gzip header and the CPU cost outweigh the saving.
const compressMinBytes = 1024

// compressibleType reports whether a Content-Type names a text-like payload that deflate shrinks well. Images, fonts
// (woff/woff2), archives and other already-compressed formats are deliberately absent.
func compressibleType(contentType string) bool {
	mediaType, _, err := mime.ParseMediaType(contentType)
	if err != nil {
		return false
	}
	switch {
	case strings.HasPrefix(mediaType, "text/"):
		return true
	case strings.HasSuffix(mediaType, "+json"), strings.HasSuffix(mediaType, "+xml"):
		return true
	}
	switch mediaType {
	case "application/json", "application/javascript", "application/xml", "application/wasm", "image/svg+xml", "image/x-icon", "font/ttf", "font/otf":
		return true
	}
	return false
}

// acceptsGzip parses Accept-Encoding and reports whether gzip (or *) is acceptable with a non-zero quality.
func acceptsGzip(header http.Header) bool {
	value := header.Get("Accept-Encoding")
	if value == "" {
		return false
	}
	accepted := false
	for _, part := range strings.Split(value, ",") {
		name, params, _ := strings.Cut(strings.TrimSpace(part), ";")
		name = strings.ToLower(strings.TrimSpace(name))
		if name != "gzip" && name != "x-gzip" && name != "*" {
			continue
		}
		quality := 1.0
		if _, q, ok := strings.Cut(params, "q="); ok {
			if parsed, err := strconv.ParseFloat(strings.TrimSpace(q), 64); err == nil {
				quality = parsed
			}
		}
		if name == "*" {
			if quality > 0 && !accepted {
				accepted = true
			}
			continue
		}
		return quality > 0
	}
	return accepted
}

func addVary(header http.Header, value string) {
	for _, existing := range header.Values("Vary") {
		for _, token := range strings.Split(existing, ",") {
			if strings.EqualFold(strings.TrimSpace(token), value) || strings.TrimSpace(token) == "*" {
				return
			}
		}
	}
	header.Add("Vary", value)
}

// compressResponses gzips the JSON answers of the RPC and sync routes when the client accepts it. Every other route
// stays uncompressed: sign-in answers hold tokens, downloads need Content-Length and Range, streams must
// not wait. Request bodies are not decoded here, because the handlers limit what they unpack.
var compressResponses = func() func(http.Handler) http.HandlerFunc {
	wrap, err := gzhttp.NewWrapper(
		// Released clients and browsers were only ever sent gzip.
		gzhttp.EnableZstd(false),
		gzhttp.MinSize(compressMinBytes),
		gzhttp.ContentTypeFilter(compressibleType),
		gzhttp.AllowCompressedRequests(false),
	)
	if err != nil {
		panic(err)
	}
	return wrap
}()
