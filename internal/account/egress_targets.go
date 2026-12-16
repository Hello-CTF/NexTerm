package account

import (
	"context"

	"github.com/Hello-CTF/NexTerm/internal/netguard"
)

// EgressServerHostSettingKey holds the administrator's switch that lets the connections the server opens for an
// account (SSH, Telnet, databases, remote desktops, Kubernetes, AI providers and the like) reach the server host:
// loopback and the server's own addresses. It is off until turned on.
const EgressServerHostSettingKey = "server.egress_server_host"

// EgressPrivateTargetsSettingKey holds the administrator's switch that lets those connections reach private network
// addresses. Unlike the remote forward switch it is on until turned off.
const EgressPrivateTargetsSettingKey = "server.egress_private_targets"

// EgressUnresolvedViaProxySettingKey holds the administrator's switch that lets a name the server cannot resolve go to
// the operator's proxy (the environment's HTTP proxy), which resolves it itself and so is not checked. It is off until
// turned on.
const EgressUnresolvedViaProxySettingKey = "server.egress_unresolved_via_proxy"

// EgressPinProxyTargetsSettingKey holds the administrator's switch that sends HTTPS requests through the operator's
// proxy as a CONNECT to the checked address instead of the name. It is off until turned on, because a proxy that
// allows traffic by name refuses those requests.
const EgressPinProxyTargetsSettingKey = "server.egress_pin_proxy_targets"

// EgressTargetSettings reads the administrator's outbound connection settings from the setting table. The list of
// refused addresses is shared with remote forwards.
func EgressTargetSettings(ctx context.Context, settings SettingReader) (netguard.Settings, error) {
	serverHost, _, err := settings.SettingGet(ctx, EgressServerHostSettingKey)
	if err != nil {
		return netguard.Settings{}, err
	}
	private, found, err := settings.SettingGet(ctx, EgressPrivateTargetsSettingKey)
	if err != nil {
		return netguard.Settings{}, err
	}
	unresolved, _, err := settings.SettingGet(ctx, EgressUnresolvedViaProxySettingKey)
	if err != nil {
		return netguard.Settings{}, err
	}
	pin, _, err := settings.SettingGet(ctx, EgressPinProxyTargetsSettingKey)
	if err != nil {
		return netguard.Settings{}, err
	}
	denied, _, err := settings.SettingGet(ctx, ForwardDeniedTargetsSettingKey)
	if err != nil {
		return netguard.Settings{}, err
	}
	deny, _, err := netguard.ParsePrefixList(denied)
	if err != nil {
		return netguard.Settings{}, err
	}
	return netguard.Settings{
		AllowServerHost:         serverHost == "true",
		AllowPrivate:            !found || private != "false",
		AllowUnresolvedViaProxy: unresolved == "true",
		PinProxyTargets:         pin == "true",
		Deny:                    deny,
	}, nil
}

// EgressServerHostAllowed reports whether the server's own connections for accounts may reach the server host.
func (a *Accounts) EgressServerHostAllowed(ctx context.Context) (bool, error) {
	return a.boolSetting(ctx, EgressServerHostSettingKey)
}

func (a *Accounts) SetEgressServerHostAllowed(ctx context.Context, allowed bool) error {
	return a.setBoolSetting(ctx, EgressServerHostSettingKey, allowed)
}

// EgressPrivateTargetsAllowed reports whether the server's own connections for accounts may reach private networks;
// an unset switch allows them.
func (a *Accounts) EgressPrivateTargetsAllowed(ctx context.Context) (bool, error) {
	value, err := a.stringSetting(ctx, EgressPrivateTargetsSettingKey)
	return value != "false", err
}

func (a *Accounts) SetEgressPrivateTargetsAllowed(ctx context.Context, allowed bool) error {
	return a.setBoolSetting(ctx, EgressPrivateTargetsSettingKey, allowed)
}

// EgressUnresolvedViaProxyAllowed reports whether a name the server cannot resolve may go to the operator's proxy.
func (a *Accounts) EgressUnresolvedViaProxyAllowed(ctx context.Context) (bool, error) {
	return a.boolSetting(ctx, EgressUnresolvedViaProxySettingKey)
}

func (a *Accounts) SetEgressUnresolvedViaProxyAllowed(ctx context.Context, allowed bool) error {
	return a.setBoolSetting(ctx, EgressUnresolvedViaProxySettingKey, allowed)
}

// EgressPinProxyTargets reports whether HTTPS requests through the operator's proxy go to the checked address.
func (a *Accounts) EgressPinProxyTargets(ctx context.Context) (bool, error) {
	return a.boolSetting(ctx, EgressPinProxyTargetsSettingKey)
}

func (a *Accounts) SetEgressPinProxyTargets(ctx context.Context, pin bool) error {
	return a.setBoolSetting(ctx, EgressPinProxyTargetsSettingKey, pin)
}
