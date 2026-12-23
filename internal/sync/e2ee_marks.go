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
	// Except are links the user separated from this account with E2EEForget. A server there that names this user id
	// stands for some other account.
	Except []e2eeAccountLink `json:"except,omitempty"`
	// Claimed are separated links whose server called that other account encrypted. The memory of it outlives this mark.
	Claimed []e2eeAccountLink `json:"claimed,omitempty"`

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

func (m *e2eeAccountMark) excepts(link e2eeAccountLink) bool { return slices.Contains(m.Except, link) }

// ordinaryLink is a link the user decided about: its server may read the data of this device although the device knows
// an encrypted account. An attempt to turn encryption on that ends without a switch restores the link it took away, because
// the account synced as an ordinary one until then. Nothing else may add one, or a server could plant it before the first mark is written.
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
	own := r.own(link, userID)
	recorded := r.isOrdinary(link, userID) || own != nil && !own.damaged && own.names(link)
	for _, mark := range r.marks {
		if mark.UserID != userID && mark.protects() && mark.names(link) && !(mark.damaged && recorded) {
			others = append(others, mark)
		}
	}
	return others
}

// own returns the mark of the user id, unless the link was separated from that account.
func (r *e2eeRecords) own(link e2eeAccountLink, userID string) *e2eeAccountMark {
	if mark := r.marks[userID]; mark != nil && !mark.excepts(link) {
		return mark
	}
	return nil
}

func (r *e2eeRecords) excepted(link e2eeAccountLink, userID string) bool {
	mark := r.marks[userID]
	return mark != nil && mark.excepts(link)
}

// phase is the phase of the account at a link its mark names. Another server that merely claims the user id takes no part
// in a switch.
func (r *e2eeRecords) phase(link e2eeAccountLink, userID string) e2eePhase {
	if mark := r.own(link, userID); mark != nil && mark.names(link) {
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
	if own := r.own(link, userID); own != nil && own.protects() {
		if own.Phase == e2eePhaseSwitching {
			return E2EEStateSwitching // also at another address of the account, where its outcome is just as open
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

// markRows returns the changed rows for remembering the account at a link in a phase.
func (r *e2eeRecords) markRows(link e2eeAccountLink, userID string, phase e2eePhase) (map[string]string, error) {
	mark := e2eeAccountMark{UserID: userID, Phase: phase}
	known := r.marks[userID]
	changed := true
	if known != nil && !known.damaged {
		mark.Links, mark.Except, mark.Claimed = slices.Clone(known.Links), slices.Clone(known.Except), slices.Clone(known.Claimed)
		changed = known.Phase != phase
	}
	if !(&mark).names(link) {
		mark.Links, changed = append(mark.Links, link), true
	}
	if mark.excepts(link) {
		mark.Except, changed = withoutLink(mark.Except, link), true
		mark.Claimed = withoutLink(mark.Claimed, link)
	}
	rows := map[string]string{}
	if changed {
		encoded, err := json.Marshal(mark)
		if err != nil {
			return nil, err
		}
		rows[settingE2EEAccount+userID] = string(encoded)
	}
	ordinary := slices.Clone(r.ordinary)
	switch {
	case !mark.protects():
		// A cancelled switch: the user decided that the account is ordinary.
		if known != nil && known.protects() {
			ordinary = withOrdinary(ordinary, link, userID)
		}
	case !r.protecting():
		// The first encrypted account of this device. Every other link needs a decision from now on.
		ordinary = nil
	default:
		ordinary = slices.DeleteFunc(ordinary, func(known ordinaryLink) bool {
			return known.e2eeAccountLink == link || known.UserID == userID && !mark.excepts(known.e2eeAccountLink)
		})
	}
	if !slices.Equal(ordinary, r.ordinary) {
		encoded, err := json.Marshal(ordinary)
		if err != nil {
			return nil, err
		}
		rows[settingE2EEOrdinary] = string(encoded)
	}
	return rows, nil
}

// separate returns the mark row without the link, or false when the mark names no other link.
func (m *e2eeAccountMark) separate(link e2eeAccountLink, except bool) (string, bool, error) {
	kept := *m
	kept.Links = withoutLink(m.Links, link)
	if m.damaged || len(kept.Links) == 0 {
		return "", false, nil
	}
	if except && !m.excepts(link) {
		kept.Except = append(slices.Clone(m.Except), link)
	}
	encoded, err := json.Marshal(kept)
	return string(encoded), err == nil, err
}

// replaceKeyless takes the link out of the marks without keys of other user ids, before the newest one gets it. A server
// could otherwise add a mark with every sign-in.
func (r *e2eeRecords) replaceKeyless(link e2eeAccountLink, userID string, rows map[string]string) (removed []string, err error) {
	for _, mark := range r.marks {
		if mark.UserID == userID || mark.keys || mark.damaged || !mark.names(link) {
			continue
		}
		row, kept, err := mark.separate(link, false)
		if err != nil {
			return nil, err
		}
		if kept {
			rows[settingE2EEAccount+mark.UserID] = row
		} else {
			removed = append(removed, settingE2EEAccount+mark.UserID)
		}
	}
	return removed, nil
}

// withoutLink returns list without the link in any spelling.
func withoutLink(list []e2eeAccountLink, link e2eeAccountLink) []e2eeAccountLink {
	return slices.DeleteFunc(slices.Clone(list), func(known e2eeAccountLink) bool { return canonicalLink(known) == link })
}

// claimRow returns the mark row that remembers an encrypted account at a separated link, or "" when nothing changes.
func (m *e2eeAccountMark) claimRow(link e2eeAccountLink) (string, error) {
	if m.damaged || slices.Contains(m.Claimed, link) {
		return "", nil
	}
	claimed := *m
	claimed.Claimed = append(slices.Clone(m.Claimed), link)
	encoded, err := json.Marshal(claimed)
	return string(encoded), err
}

// successorRow returns the mark that takes the place of a removed one, or "": it knows that the accounts at the
// separated links are encrypted, except where the user confirmed an ordinary one, and holds no keys.
func (r *e2eeRecords) successorRow(mark *e2eeAccountMark, link e2eeAccountLink) (string, error) {
	links := slices.DeleteFunc(withoutLink(mark.Claimed, link), func(claimed e2eeAccountLink) bool { return r.isOrdinary(claimed, mark.UserID) })
	if len(links) == 0 {
		return "", nil
	}
	encoded, err := json.Marshal(e2eeAccountMark{UserID: mark.UserID, Links: links})
	return string(encoded), err
}

func withOrdinary(list []ordinaryLink, link e2eeAccountLink, userID string) []ordinaryLink {
	entry := ordinaryLink{link, userID}
	if slices.Contains(list, entry) {
		return list
	}
	return append(slices.Clip(list), entry)
}

// rememberOrdinary records the user's decision that the link may sync as an ordinary account.
func (e *Engine) rememberOrdinary(ctx context.Context, config RemoteConfig, userID string) error {
	records, err := e.loadE2EERecords(ctx)
	if err != nil {
		return err
	}
	link := e2eeLink(config)
	if records.isOrdinary(link, userID) {
		return nil
	}
	encoded, err := json.Marshal(withOrdinary(records.ordinary, link, userID))
	if err != nil {
		return err
	}
	return e.store.SettingSet(ctx, settingE2EEOrdinary, string(encoded))
}

// dropPrepared removes keys that never became part of the account and keeps the mark that it is encrypted.
func (e *Engine) dropPrepared(ctx context.Context, link e2eeAccountLink, userID string) error {
	records, err := e.loadE2EERecords(ctx)
	if err != nil {
		return err
	}
	rows, err := records.markRows(link, userID, e2eePhaseActive)
	if err != nil {
		return err
	}
	return e.store.SettingSetManyDelete(ctx, rows, e2eeKeyRows(userID)...)
}
