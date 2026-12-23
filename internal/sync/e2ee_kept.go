package sync

import (
	"context"
	"slices"
	"strings"

	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/msg"
)

// Keys this device holds for the account id the linked server names, but knows at other addresses. Either the account
// has several addresses, or another server claims its id. Two ways lead out: E2EERejoin when the server proves to have the
// same account, and E2EEForgetEverywhere when the user gives the keys up.

// E2EEAddress is a server address and a user name, as the user would enter them.
type E2EEAddress struct {
	URL      string `json:"url"`
	Username string `json:"username"`
}

func (a E2EEAddress) link() e2eeAccountLink {
	return canonicalLink(e2eeAccountLink{URL: linkURLWithScheme(a.URL), Username: a.Username})
}

// elsewhere lists the addresses of the account other than the link.
func (m *e2eeAccountMark) elsewhere(link e2eeAccountLink) []E2EEAddress {
	addresses := []E2EEAddress{}
	if m != nil {
		for _, known := range withoutLink(m.Links, link) {
			addresses = append(addresses, E2EEAddress(known))
		}
	}
	return addresses
}

func addressText(addresses []E2EEAddress) string {
	texts := []string{}
	for _, address := range addresses {
		texts = append(texts, address.URL+" ("+address.Username+")")
	}
	return strings.Join(texts, ", ")
}

// notSwitching explains why there is no switch to settle here, and where it is.
func (r *e2eeRecords) notSwitching(link e2eeAccountLink, userID string) error {
	if own := r.own(link, userID); own != nil && own.Phase == e2eePhaseSwitching {
		return ipc.NewError(ipc.CodeBadParam, msg.Sprintf("End-to-end encryption was being turned on at another address of this account: %s. Link that address to settle it.", addressText(own.elsewhere(link))))
	}
	return ipc.NewError(ipc.CodeBadParam, msg.T("End-to-end encryption is not being turned on for this account"))
}

// keptElsewhere lists the other addresses of the keys this device holds for the user id, when it does not use them for
// the link.
func (r *e2eeRecords) keptElsewhere(link e2eeAccountLink, userID string) []E2EEAddress {
	if mark := r.marks[userID]; mark != nil && mark.keys && (mark.excepts(link) || !mark.names(link)) {
		return mark.elsewhere(link)
	}
	return nil
}

// E2EERejoin uses the keys this device kept for the account at a link the user separated from it. The link is part of the
// account again only if the server's log and manifest continue what the keys have seen; otherwise nothing changes.
func (s *Service) E2EERejoin(ctx context.Context) error {
	err := s.withEncrypted(ctx, func(config RemoteConfig, session *remoteSession, a *encryptedAccount) error {
		if a.excepted {
			records, err := s.engine.loadE2EERecords(ctx)
			if err != nil {
				return err
			}
			if mark := records.marks[a.userID]; mark == nil || !mark.keys {
				return ipc.NewError(ipc.CodeNotFound, msg.T("This device holds no encryption keys for this account"))
			}
		}
		excepted := a.excepted
		a.excepted, a.rejoining = false, excepted
		defer func() { a.rejoining = false }()
		// The step that stores the verified state also takes the link back.
		err := session.verify(ctx, config, session)
		if err == nil || !excepted {
			return err
		}
		a.excepted, a.device, a.keys = true, nil, nil
		if e2eeStateOf(err) == "" {
			return err
		}
		a.setState(E2EEStateNeedsApproval)
		return ipc.WrapError(ipc.CodeForbidden, msg.T("The account on this server does not match the encryption keys kept on this device. Nothing was changed."), err)
	})
	if err == nil {
		s.wake()
	}
	return err
}

// E2EEKeptAddresses are the addresses whose keys E2EEForgetEverywhere removes besides the linked one.
type E2EEKeptAddresses struct {
	Addresses []E2EEAddress `json:"addresses"`
	// Unknown is set when the record of the addresses is damaged, so that there may be others.
	Unknown bool `json:"unknown,omitempty"`
}

// E2EEForgetEverywhere removes the keys for the linked account id at every address, for good. Every address needs an
// approval again afterwards, so the user has to confirm them: unless confirmed says exactly what this device knows,
// nothing changes and that is returned. A nil confirmed only asks. The answer is nil once the keys are gone.
func (s *Service) E2EEForgetEverywhere(ctx context.Context, confirmed *E2EEKeptAddresses) (unconfirmed *E2EEKeptAddresses, err error) {
	if err := s.requireDesktop(); err != nil {
		return nil, err
	}
	release, err := s.engine.holdOp(ctx)
	if err != nil {
		return nil, err
	}
	defer release()
	secret, err := s.readLinkSecret(ctx)
	if err != nil {
		return nil, err
	}
	config := remoteConfigFromSecret(secret)
	session := s.engine.cachedSession(config)
	userID := s.rememberedAccount(ctx)
	if session != nil {
		userID = session.userID
	}
	records, err := s.engine.loadE2EERecords(ctx)
	if err != nil {
		return nil, err
	}
	mark, link := records.marks[userID], e2eeLink(config)
	if mark == nil {
		return nil, ipc.NewError(ipc.CodeNotFound, msg.T("This device holds no encryption keys for this account"))
	}
	others := mark.elsewhere(link)
	known := &E2EEKeptAddresses{Addresses: others, Unknown: mark.damaged}
	if confirmed == nil || confirmed.Unknown != known.Unknown {
		return known, nil
	}
	named := map[e2eeAccountLink]bool{}
	for _, address := range confirmed.Addresses {
		named[address.link()] = true
	}
	if len(named) != len(others) || slices.ContainsFunc(others, func(address E2EEAddress) bool { return !named[address.link()] }) {
		return known, nil
	}
	rows := map[string]string{}
	removed, err := s.engine.dropMark(ctx, records, mark, link, rows)
	if err != nil {
		return nil, err
	}
	if err := s.engine.store.SettingSetManyDelete(ctx, rows, append(removed, settingLinkSession)...); err != nil {
		return nil, err
	}
	if session != nil {
		s.engine.reopen(ctx, config, session)
	}
	s.wake()
	return nil, nil
}

// dropMark returns the rows to delete for an account this device forgets. It adds the mark that stays for separated
// links to rows.
func (e *Engine) dropMark(ctx context.Context, records *e2eeRecords, mark *e2eeAccountMark, link e2eeAccountLink, rows map[string]string) ([]string, error) {
	if err := e.resetSyncProgress(ctx, mark.UserID); err != nil {
		return nil, err
	}
	successor, err := records.successorRow(mark, link)
	if err != nil {
		return nil, err
	}
	if successor != "" {
		rows[settingE2EEAccount+mark.UserID] = successor
		return e2eeKeyRows(mark.UserID), nil
	}
	return append(e2eeKeyRows(mark.UserID), settingE2EEAccount+mark.UserID), nil
}
