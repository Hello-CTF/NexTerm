package sync

import (
	"context"
	"encoding/json"
	"net/netip"
	"net/url"
	"path"
	"slices"
	"strings"

	"golang.org/x/net/idna"
)

// e2eePhase is how far this device is with an account it holds keys for. An unknown phase protects like an active one.
type e2eePhase string

const (
	e2eePhaseActive e2eePhase = ""
	// Keys are stored for turning encryption on; the account is ordinary and syncs as such.
	e2eePhasePrepared e2eePhase = "prepared"
	// The switch request may have been sent. Whether the account is encrypted is open, so nothing readable is sent.
	e2eePhaseSwitching e2eePhase = "switching"
	// The user gave a switch up. The account syncs as an ordinary one, but the request may still take effect.
	e2eePhaseCancelled e2eePhase = "cancelled"
	// The server calls the account encrypted while the keys were only prepared, and its log was not seen yet.
	e2eePhaseClaimed e2eePhase = "claimed"
)

type e2eeAccountLink struct {
	URL      string `json:"url"`
	Username string `json:"username"`
}

type e2eeAccountMark struct {
	UserID string            `json:"userId"`
	Links  []e2eeAccountLink `json:"links"`
	Phase  e2eePhase         `json:"phase,omitempty"`

	// damaged stands for a row that is gone or cannot be read. It names every link, because its own ones are unknown.
	damaged bool
	// keys is set when any key row of the account exists.
	keys bool
}

// protects reports whether the account must not be treated as ordinary.
func (m *e2eeAccountMark) protects() bool {
	return m.Phase != e2eePhasePrepared && m.Phase != e2eePhaseCancelled
}

func (m *e2eeAccountMark) names(link e2eeAccountLink) bool {
	return m.damaged || slices.ContainsFunc(m.Links, func(known e2eeAccountLink) bool { return canonicalLink(known) == link })
}

// ordinaryLink is a link that synced as an ordinary account before this device knew an encrypted one, or that the user
// confirmed since.
type ordinaryLink struct {
	e2eeAccountLink
	UserID string `json:"userId"`
}

// e2eeRecords is what this device remembers about its accounts, independent of what a server says.
type e2eeRecords struct {
	marks    map[string]*e2eeAccountMark
	ordinary []ordinaryLink
}

func e2eeLink(config RemoteConfig) e2eeAccountLink {
	return canonicalLink(e2eeAccountLink{URL: config.URL, Username: config.Username})
}

// canonicalLink gives all spellings of one address the same form. Different names of one server stay different; the
// confirmation of an ordinary account next to an encrypted one covers those.
func canonicalLink(link e2eeAccountLink) e2eeAccountLink {
	username := strings.ToLower(strings.TrimSpace(link.Username))
	raw := strings.TrimSpace(link.URL)
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Host == "" {
		return e2eeAccountLink{URL: raw, Username: username}
	}
	scheme := strings.ToLower(parsed.Scheme)
	host := strings.TrimRight(parsed.Hostname(), ".")
	if address, err := netip.ParseAddr(host); err == nil {
		if host = address.Unmap().String(); strings.Contains(host, ":") {
			host = "[" + host + "]"
		}
	} else if ascii, err := idna.Lookup.ToASCII(host); err == nil {
		host = strings.TrimRight(ascii, ".")
	}
	host = strings.ToLower(host)
	port := strings.TrimLeft(parsed.Port(), "0")
	if port != "" && (scheme != "https" || port != "443") && (scheme != "http" || port != "80") {
		host += ":" + port
	}
	return e2eeAccountLink{URL: scheme + "://" + host + strings.TrimRight(path.Clean("/"+parsed.Path), "/"), Username: username}
}

func (e *Engine) loadE2EERecords(ctx context.Context) (*e2eeRecords, error) {
	rows, err := e.store.SettingListPrefix(ctx, settingE2EEPrefix)
	if err != nil {
		return nil, err
	}
	records := &e2eeRecords{marks: map[string]*e2eeAccountMark{}}
	for key, value := range rows {
		if userID, ok := strings.CutPrefix(key, settingE2EEAccount); ok {
			mark := &e2eeAccountMark{}
			if json.Unmarshal([]byte(value), mark) != nil || len(mark.Links) == 0 {
				mark = &e2eeAccountMark{damaged: true}
			}
			mark.UserID = userID
			records.marks[userID] = mark
		}
	}
	for key, value := range rows {
		if key == settingE2EEOrdinary {
			// An unreadable list only makes the user confirm again.
			if json.Unmarshal([]byte(value), &records.ordinary) != nil {
				records.ordinary = nil
			}
			continue
		}
		for _, prefix := range []string{settingE2EEDevice, settingE2EEPin, settingE2EELog} {
			if userID, ok := strings.CutPrefix(key, prefix); ok {
				if records.marks[userID] == nil {
					// Keys whose mark is gone still say that the account is encrypted.
					records.marks[userID] = &e2eeAccountMark{UserID: userID, damaged: true}
				}
				records.marks[userID].keys = true
			}
		}
	}
	return records, nil
}

func (r *e2eeRecords) protecting() bool {
	for _, mark := range r.marks {
		if mark.protects() {
			return true
		}
	}
	return false
}

// others returns the encrypted accounts the link stood for under another user id. A damaged mark does not count for a
// link this device has recorded with this user id.
func (r *e2eeRecords) others(link e2eeAccountLink, userID string) (others []*e2eeAccountMark) {
	own := r.marks[userID]
	recorded := r.isOrdinary(link, userID) || own != nil && !own.damaged && own.names(link)
	for _, mark := range r.marks {
		if mark.UserID != userID && mark.protects() && mark.names(link) && !(mark.damaged && recorded) {
			others = append(others, mark)
		}
	}
	return others
}

func (r *e2eeRecords) phase(userID string) e2eePhase {
	if mark := r.marks[userID]; mark != nil {
		return mark.Phase
	}
	return e2eePhaseActive
}

// bar returns why this device must not talk to the server about the account, or "". The user id and the mode are only
// what the server claims.
func (r *e2eeRecords) bar(link e2eeAccountLink, userID string, encrypted bool) E2EEState {
	others := r.others(link, userID)
	if slices.ContainsFunc(others, func(mark *e2eeAccountMark) bool { return mark.keys }) {
		return E2EEStateOtherAccount
	}
	if encrypted {
		return ""
	}
	if own := r.marks[userID]; own != nil && own.protects() {
		if own.Phase == e2eePhaseSwitching {
			return E2EEStateSwitching
		}
		return E2EEStateDowngraded
	}
	if len(others) > 0 {
		return E2EEStateDowngraded
	}
	if r.protecting() && !r.isOrdinary(link, userID) {
		return E2EEStateUnconfirmed
	}
	return ""
}

func (r *e2eeRecords) isOrdinary(link e2eeAccountLink, userID string) bool {
	return slices.Contains(r.ordinary, ordinaryLink{link, userID})
}

// markRows returns the changed rows for remembering the account in a phase.
func (e *Engine) markRows(ctx context.Context, records *e2eeRecords, link e2eeAccountLink, userID string, phase e2eePhase) (map[string]string, error) {
	mark := e2eeAccountMark{UserID: userID, Phase: phase}
	changed := true
	if known := records.marks[userID]; known != nil && !known.damaged {
		mark.Links = slices.Clone(known.Links)
		changed = known.Phase != phase
	}
	if !(&mark).names(link) {
		mark.Links, changed = append(mark.Links, link), true
	}
	rows := map[string]string{}
	if changed {
		encoded, err := json.Marshal(mark)
		if err != nil {
			return nil, err
		}
		rows[settingE2EEAccount+userID] = string(encoded)
	}
	ordinary := slices.Clone(records.ordinary)
	if !mark.protects() {
		// A cancelled switch: the user decided that the account is ordinary.
		if known := records.marks[userID]; known != nil && known.protects() {
			ordinary = withOrdinary(ordinary, link, userID)
		}
	} else {
		if !records.protecting() {
			// The first encrypted account of this device. The link used until now is known to be ordinary, also when an
			// older version synced it and recorded nothing else.
			if raw, found, err := e.store.SettingGet(ctx, settingLinkAccount); err != nil {
				return nil, err
			} else if last := (linkAccount{}); found && json.Unmarshal([]byte(raw), &last) == nil && last.UserID != "" {
				address, username, _ := strings.Cut(last.Key, "\x00")
				ordinary = withOrdinary(ordinary, canonicalLink(e2eeAccountLink{URL: address, Username: username}), last.UserID)
			}
		}
		ordinary = slices.DeleteFunc(ordinary, func(known ordinaryLink) bool { return known.e2eeAccountLink == link || known.UserID == userID })
	}
	if !slices.Equal(ordinary, records.ordinary) {
		encoded, err := json.Marshal(ordinary)
		if err != nil {
			return nil, err
		}
		rows[settingE2EEOrdinary] = string(encoded)
	}
	return rows, nil
}

func withOrdinary(list []ordinaryLink, link e2eeAccountLink, userID string) []ordinaryLink {
	entry := ordinaryLink{link, userID}
	if slices.Contains(list, entry) {
		return list
	}
	return append(slices.Clip(list), entry)
}

// rememberOrdinary records that the link synced, or may sync, as an ordinary account.
func (e *Engine) rememberOrdinary(ctx context.Context, config RemoteConfig, userID string) error {
	entry := ordinaryLink{e2eeLink(config), userID}
	if e.ordinaryKnown == entry {
		return nil
	}
	records, err := e.loadE2EERecords(ctx)
	if err != nil {
		return err
	}
	if !records.isOrdinary(entry.e2eeAccountLink, userID) {
		encoded, err := json.Marshal(withOrdinary(records.ordinary, entry.e2eeAccountLink, userID))
		if err != nil {
			return err
		}
		if err := e.store.SettingSet(ctx, settingE2EEOrdinary, string(encoded)); err != nil {
			return err
		}
	}
	e.ordinaryKnown = entry
	return nil
}

// settledRows ends the phases before active once the server's verified log holds this device's keys.
func (e *Engine) settledRows(records *e2eeRecords, userID string) (map[string]string, error) {
	mark := e2eeAccountMark{UserID: userID}
	if known := records.marks[userID]; known != nil {
		mark.Links = known.Links
	}
	encoded, err := json.Marshal(mark)
	if err != nil {
		return nil, err
	}
	return map[string]string{settingE2EEAccount + userID: string(encoded)}, nil
}

// dropPrepared removes keys that never became part of the account and keeps the mark that it is encrypted.
func (e *Engine) dropPrepared(ctx context.Context, userID string) error {
	records, err := e.loadE2EERecords(ctx)
	if err != nil {
		return err
	}
	rows, err := e.settledRows(records, userID)
	if err != nil {
		return err
	}
	return e.store.SettingSetManyDelete(ctx, rows, e2eeKeyRows(userID)...)
}
