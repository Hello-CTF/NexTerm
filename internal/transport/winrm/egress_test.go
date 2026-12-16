package winrm

import (
	"context"
	"testing"

	"github.com/Hello-CTF/NexTerm/internal/netguard"
	"github.com/Hello-CTF/NexTerm/internal/netguard/netguardtest"
	"github.com/Hello-CTF/NexTerm/internal/transport/base"
)

func TestEgressPolicyOnTheWinRMEndpoint(t *testing.T) {
	netguardtest.Run(t, func(ctx context.Context, egress *netguard.Egress, host string, port int) error {
		transport, err := New(Config{Host: host, Port: port, User: "u", Password: "p", Dial: egress.Dialer(ctx, nil)})
		if err != nil {
			return err
		}
		defer transport.Close()
		_, err = transport.Exec(ctx, "hostname", base.ExecOptions{})
		return err
	})
}
