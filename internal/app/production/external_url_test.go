package production

import (
	"encoding/json"
	"testing"

	"github.com/Hello-CTF/NexTerm/internal/ipc"
)

func TestOpenExternalURLAllowsOnlyWebAndMail(t *testing.T) {
	var opened []string
	dispatcher := ipc.NewDispatcher()
	if err := registerExternalURLCommand(dispatcher, func(address string) { opened = append(opened, address) }); err != nil {
		t.Fatal(err)
	}
	for input, want := range map[string]string{
		"https://example.com/a?b=c#d":  "https://example.com/a?b=c#d",
		" http://10.0.0.1:8080 ":       "http://10.0.0.1:8080",
		"HTTPS://example.com":          "https://example.com",
		"https://[::1]:8443/":          "https://[::1]:8443/",
		"https://例え.jp:81/パス":          "https://xn--r8jz45g.jp:81/%E3%83%91%E3%82%B9",
		"mailto:ops@example.com":       "mailto:ops@example.com",
		"":                             "",
		"example.com":                  "",
		"https://":                     "",
		"mailto:":                      "",
		"file:///etc/passwd":           "",
		"javascript:alert(1)":          "",
		"tel:112":                      "",
		"ssh://root@example.com":       "",
		"nexterm://connect":            "",
		"itms-services://?action=x":    "",
		"https://example.com/\nx":      "",
		"mailto:a@example.com\u202e.b": "",
	} {
		opened = nil
		args, _ := json.Marshal(externalURLRequest{URL: input})
		response := dispatcher.Dispatch(t.Context(), ipc.Request{Command: "open_external_url", Args: args}, ipc.Environment{})
		if want == "" {
			if response.OK || response.Error.Code != ipc.CodeBadParam || len(opened) != 0 {
				t.Errorf("%q: response %+v, opened %q; want a refusal", input, response, opened)
			}
			continue
		}
		if !response.OK || len(opened) != 1 || opened[0] != want {
			t.Errorf("%q: response %+v, opened %q; want %q", input, response, opened, want)
		}
	}
}

func TestOpenExternalURLWithoutNativeShell(t *testing.T) {
	dispatcher := ipc.NewDispatcher()
	if err := registerExternalURLCommand(dispatcher, nil); err != nil {
		t.Fatal(err)
	}
	response := dispatcher.Dispatch(t.Context(), ipc.Request{Command: "open_external_url", Args: json.RawMessage(`{"url":"https://example.com"}`)}, ipc.Environment{})
	if response.OK || response.Error.Code != ipc.CodeUnsupported {
		t.Fatalf("response = %+v", response)
	}
}
