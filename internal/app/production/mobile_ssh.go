package production

import (
	"runtime"

	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/msg"
	"github.com/Hello-CTF/NexTerm/internal/store"
)

func mobileGOOS(goos string) bool {
	return goos == "ios" || goos == "android"
}

func (c *productionConnector) hostGOOS() string {
	if c.goos != "" {
		return c.goos
	}
	return runtime.GOOS
}

// applyMobileSSHLimits refuses the settings of a synced host that cannot work on a phone or tablet: there is no SSH
// agent to sign in with, and iOS starts no program. Agent forwarding is only left out, because the host is still
// usable without it; the interface says so when it connects.
func applyMobileSSHLimits(options *productionAssetOptions, goos string) error {
	if !mobileGOOS(goos) {
		return nil
	}
	if err := mobileProxyCommandError(options.ProxyCommand, goos); err != nil {
		return err
	}
	if options.AuthKind == "agent" {
		err := ipc.NewError(ipc.CodeUnsupported, msg.T("Phones and tablets have no SSH agent to sign in with. Use a password or a private key for this host"))
		return inheritedError(*options, store.InheritAuth, msg.T("Authentication method"), err)
	}
	options.ForwardAgent = false
	options.AgentSocket = ""
	return nil
}

func mobileProxyCommandError(command, goos string) error {
	if goos != "ios" || command == "" {
		return nil
	}
	return ipc.NewError(ipc.CodeUnsupported, msg.T("iOS and iPadOS cannot run the ProxyCommand of this host. Use a jump host or a SOCKS/HTTP proxy instead"))
}
