package production

import (
	"context"
	"net/url"
	"strings"

	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/msg"
	"golang.org/x/net/idna"
)

type externalURLRequest struct {
	URL string `json:"url"`
}

// registerExternalURLCommand serves the native shells that can open a link only through their own API; open is nil
// where the frontend opens links itself.
func registerExternalURLCommand(dispatcher *ipc.Dispatcher, open func(string)) error {
	return ipc.Register(dispatcher, "open_external_url", func(_ context.Context, _ *ipc.Call, input externalURLRequest) (any, error) {
		if open == nil {
			return nil, ipc.NewError(ipc.CodeUnsupported, msg.T("This build cannot open links itself"))
		}
		address, ok := externalURL(input.URL)
		if !ok {
			return nil, ipc.NewError(ipc.CodeBadParam, msg.T("Only web addresses (http, https) and mailto links can be opened"))
		}
		open(address)
		return nil, nil
	})
}

// externalURL accepts http, https and mailto addresses and returns them in ASCII. Links come from terminal output
// and remote hosts, so every other scheme, which could start another app, is refused. iOS drops an address it cannot
// parse without an error, hence the host name in its ASCII form.
func externalURL(raw string) (string, bool) {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return "", false
	}
	switch parsed.Scheme {
	case "http", "https":
		host := parsed.Hostname()
		if host == "" {
			return "", false
		}
		if strings.IndexFunc(host, func(r rune) bool { return r > 127 }) >= 0 {
			ascii, err := idna.Lookup.ToASCII(host)
			if err != nil {
				return "", false
			}
			if port := parsed.Port(); port != "" {
				ascii += ":" + port
			}
			parsed.Host = ascii
		}
	case "mailto":
		if parsed.Opaque == "" {
			return "", false
		}
	default:
		return "", false
	}
	address := parsed.String()
	for i := 0; i < len(address); i++ {
		if address[i] <= ' ' || address[i] > '~' {
			return "", false
		}
	}
	return address, true
}
