package sharing

import (
	"context"
	"testing"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/ids"
	"github.com/Hello-CTF/NexTerm/internal/store/query"
)

// TestDevicePreviewLinkRemembersItsDevice pins that a device link stores its device, and that resolving and listing
// it carry the device so the server can attach to the terminal again; a plain link carries none.
func TestDevicePreviewLinkRemembersItsDevice(t *testing.T) {
	fixture := newServiceFixture(t)
	owner := fixture.createUser(t, "alice")
	ctx := context.Background()
	durableID := ids.New()

	link, token, err := fixture.service.CreateDevicePreviewLink(ctx, fixture.identity(owner), "dev-1", durableID, true, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if link.DeviceID != "dev-1" || link.SessionID != durableID || link.Permission != PermissionReadWrite {
		t.Fatalf("device link = %+v", link)
	}
	sharePreviewLink := query.Use(fixture.db).SharePreviewLink
	row, err := sharePreviewLink.WithContext(ctx).Where(sharePreviewLink.ID.Eq(link.ID)).First()
	if err != nil {
		t.Fatal(err)
	}
	if row.DeviceID != "dev-1" {
		t.Fatalf("stored device = %q, want dev-1", row.DeviceID)
	}
	grant, err := fixture.service.ResolvePreview(ctx, token)
	if err != nil {
		t.Fatal(err)
	}
	if grant.DeviceID != "dev-1" || grant.SessionID != durableID || grant.OwnerID != owner.ID {
		t.Fatalf("device grant = %+v", grant)
	}

	plain, plainToken, err := fixture.service.CreatePreviewLink(ctx, fixture.identity(owner), ids.New(), false, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if plain.DeviceID != "" {
		t.Fatalf("plain link device = %q, want none", plain.DeviceID)
	}
	plainGrant, err := fixture.service.ResolvePreview(ctx, plainToken)
	if err != nil {
		t.Fatal(err)
	}
	if plainGrant.DeviceID != "" {
		t.Fatalf("plain grant device = %q, want none", plainGrant.DeviceID)
	}

	links, err := fixture.service.ListPreviewLinks(ctx, fixture.identity(owner))
	if err != nil {
		t.Fatal(err)
	}
	devices := map[string]string{}
	for _, listed := range links {
		devices[listed.ID] = listed.DeviceID
	}
	if len(devices) != 2 || devices[link.ID] != "dev-1" || devices[plain.ID] != "" {
		t.Fatalf("listed devices = %v, want dev-1 for the device link and none for the plain one", devices)
	}

	if rows := fixture.auditRows(t, auditKindPreviewCreate); len(rows) != 2 {
		t.Fatalf("create audits = %+v, want one per link", rows)
	}
	if _, _, err := fixture.service.CreateDevicePreviewLink(ctx, fixture.identity(owner), "", ids.New(), false, time.Hour); err == nil {
		t.Fatal("device link without a device accepted")
	}
	if _, _, err := fixture.service.CreateDevicePreviewLink(ctx, fixture.identity(owner), "dev-1", "", false, time.Hour); err == nil {
		t.Fatal("device link without a terminal accepted")
	}
}
