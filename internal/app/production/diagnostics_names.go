package production

import (
	"context"
	"log/slog"
	"os"
	"os/user"
	"strings"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/diagcapture"
	"github.com/Hello-CTF/NexTerm/internal/logmask"
	"github.com/Hello-CTF/NexTerm/internal/store"
)

const (
	diagnosticsNamesTimeout = 2 * time.Second
	diagnosticsNamesRetry   = 300 * time.Millisecond
)

// privateNames lists what the diagnostic recording must mask although it follows no pattern: the names the user gave
// to assets and the like, and the names of this computer and its account. With an error the result is incomplete.
func privateNames(ctx context.Context, database *store.Store) ([]logmask.Name, error) {
	var names []logmask.Name
	add := func(kind string, values ...string) {
		for _, value := range values {
			if value != "" {
				names = append(names, logmask.Name{Kind: kind, Value: value})
			}
		}
	}
	if hostname, err := os.Hostname(); err == nil {
		short, _, _ := strings.Cut(hostname, ".")
		add("host", hostname, short)
	}
	if account, err := user.Current(); err == nil {
		// Windows reports DOMAIN\name.
		add("user", account.Username[strings.LastIndexByte(account.Username, '\\')+1:], account.Name)
	}
	if database == nil {
		return names, nil
	}
	ctx, cancel := context.WithTimeout(ctx, diagnosticsNamesTimeout)
	defer cancel()
	q := database.Query()
	failed := func(err error) ([]logmask.Name, error) {
		slog.Warn("names to mask in the diagnostic recording could not be read", "error", err)
		return names, err
	}
	text := func(value *string) string {
		if value == nil {
			return ""
		}
		return *value
	}
	assets, err := q.AssetRow.WithContext(ctx).Select(q.AssetRow.Name, q.AssetRow.Host, q.AssetRow.Username).Find()
	if err != nil {
		return failed(err)
	}
	for _, row := range assets {
		add("asset", row.Name)
		add("host", text(row.Host))
		add("user", text(row.Username))
	}
	groups, err := q.AssetGroupRow.WithContext(ctx).Select(q.AssetGroupRow.Name, q.AssetGroupRow.DefaultUsername).Find()
	if err != nil {
		return failed(err)
	}
	for _, row := range groups {
		add("group", row.Name)
		add("user", text(row.DefaultUsername))
	}
	credentials, err := q.CredentialRow.WithContext(ctx).Select(q.CredentialRow.Name).Find()
	if err != nil {
		return failed(err)
	}
	for _, row := range credentials {
		add("name", row.Name)
	}
	hosts, err := q.KnownHostRow.WithContext(ctx).Select(q.KnownHostRow.Host).Find()
	if err != nil {
		return failed(err)
	}
	for _, row := range hosts {
		add("host", row.Host)
	}
	users, err := q.AppUser.WithContext(ctx).Select(q.AppUser.Username, q.AppUser.DisplayName).Find()
	if err != nil {
		return failed(err)
	}
	for _, row := range users {
		add("user", row.Username, row.DisplayName)
	}
	devices, err := q.UserDevice.WithContext(ctx).Select(q.UserDevice.Name).Find()
	if err != nil {
		return failed(err)
	}
	for _, row := range devices {
		add("device", row.Name)
	}
	return names, nil
}

// namesToMask reads the names once more after a failure, which is mostly a database that was busy for a moment.
func namesToMask(ctx context.Context, read func(context.Context) ([]logmask.Name, error)) ([]logmask.Name, error) {
	names, err := read(ctx)
	if err == nil {
		return names, nil
	}
	select {
	case <-ctx.Done():
		return names, ctx.Err()
	case <-time.After(diagnosticsNamesRetry):
	}
	return read(ctx)
}

// nameRunningCapture gives a running recording access to the names; it reads them again once a minute.
func nameRunningCapture(database *store.Store) {
	if session := diagcapture.Active(); session != nil {
		session.SetNameSource(func() ([]logmask.Name, error) { return privateNames(context.Background(), database) })
	}
}
