package leg

import "testing"

func TestIsEphemeralInterface(t *testing.T) {
	for _, skip := range []string{"awdl0", "llw0", "anpi0", "docker0", "veth9f0", "br-1234", "virbr0", "vmnet1"} {
		if !isEphemeralInterface(skip) {
			t.Fatalf("isEphemeralInterface(%q) = false; want true", skip)
		}
	}
	for _, keep := range []string{"en0", "eth0", "wlan0", "tailscale0"} {
		if isEphemeralInterface(keep) {
			t.Fatalf("isEphemeralInterface(%q) = true; want false", keep)
		}
	}
}
