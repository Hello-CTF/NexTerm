package account

import (
	"context"
	"strings"

	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/msg"
	"github.com/Hello-CTF/NexTerm/internal/netguard"
)

// ForwardPrivateTargetsSettingKey holds the administrator's switch that lets remote forwards on the server reach
// private network addresses; it is off until turned on.
const ForwardPrivateTargetsSettingKey = "server.forward_private_targets"

// ForwardDeniedTargetsSettingKey holds further addresses and CIDRs remote forwards on the server may never reach,
// one per line, such as the server's public address behind 1:1 NAT.
const ForwardDeniedTargetsSettingKey = "server.forward_denied_targets"

// maxForwardDeniedTargets bounds the list, which every remote forward connection is checked against.
const maxForwardDeniedTargets = 256

// SettingReader is the read side of the setting table the forward service is given.
type SettingReader interface {
	SettingGet(ctx context.Context, key string) (string, bool, error)
}

// ForwardTargetSettings reads the administrator's remote forward target settings from the setting table.
func ForwardTargetSettings(ctx context.Context, settings SettingReader) (netguard.Settings, error) {
	allow, found, err := settings.SettingGet(ctx, ForwardPrivateTargetsSettingKey)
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
	return netguard.Settings{AllowPrivate: found && allow == "true", Deny: deny}, nil
}

// ForwardPrivateTargetsAllowed reports whether the administrator lets remote forwards reach private network addresses.
func (a *Accounts) ForwardPrivateTargetsAllowed(ctx context.Context) (bool, error) {
	return a.boolSetting(ctx, ForwardPrivateTargetsSettingKey)
}

func (a *Accounts) SetForwardPrivateTargetsAllowed(ctx context.Context, allowed bool) error {
	return a.setBoolSetting(ctx, ForwardPrivateTargetsSettingKey, allowed)
}

// ForwardDeniedTargets lists the addresses and CIDRs the administrator refuses as remote forward targets.
func (a *Accounts) ForwardDeniedTargets(ctx context.Context) ([]string, error) {
	value, err := a.stringSetting(ctx, ForwardDeniedTargetsSettingKey)
	if err != nil {
		return nil, err
	}
	entries := []string{}
	for _, entry := range strings.Split(value, "\n") {
		if entry = strings.TrimSpace(entry); entry != "" {
			entries = append(entries, entry)
		}
	}
	return entries, nil
}

// NormalizeForwardDeniedTargets validates the entries and returns them in canonical CIDR form, without duplicates.
func NormalizeForwardDeniedTargets(entries []string) ([]string, error) {
	normalized := []string{}
	seen := map[string]struct{}{}
	for _, entry := range entries {
		prefixes, bad, err := netguard.ParsePrefixList(entry)
		if err != nil {
			return nil, ipc.NewError(ipc.CodeBadParam, msg.Sprintf("%s is not an IP address or CIDR", bad))
		}
		for _, prefix := range prefixes {
			text := prefix.String()
			if _, ok := seen[text]; ok {
				continue
			}
			seen[text] = struct{}{}
			normalized = append(normalized, text)
		}
	}
	if len(normalized) > maxForwardDeniedTargets {
		return nil, ipc.NewError(ipc.CodeBadParam, msg.Sprintf("At most %d refused addresses can be listed", maxForwardDeniedTargets))
	}
	return normalized, nil
}

// SetForwardDeniedTargets validates and stores the list; it returns the stored entries.
func (a *Accounts) SetForwardDeniedTargets(ctx context.Context, entries []string) ([]string, error) {
	normalized, err := NormalizeForwardDeniedTargets(entries)
	if err != nil {
		return nil, err
	}
	if err := a.setStringSetting(ctx, ForwardDeniedTargetsSettingKey, strings.Join(normalized, "\n")); err != nil {
		return nil, err
	}
	return normalized, nil
}
