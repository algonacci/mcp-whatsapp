package main

import (
	"context"
	"testing"

	"go.mau.fi/whatsmeow"
	waStore "go.mau.fi/whatsmeow/store"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	waLog "go.mau.fi/whatsmeow/util/log"
)

type contactSyncSource struct {
	waStore.ContactStore
	contacts map[types.JID]types.ContactInfo
}

func (s contactSyncSource) GetAllContacts(context.Context) (map[types.JID]types.ContactInfo, error) {
	return s.contacts, nil
}

type contactSyncLIDs struct {
	waStore.LIDStore
	phones map[types.JID]types.JID
}

func (s contactSyncLIDs) GetPNForLID(_ context.Context, lid types.JID) (types.JID, error) {
	return s.phones[lid], nil
}

func TestContactSyncOnConnect(t *testing.T) {
	ctx := context.Background()
	h := testHandler(Config{})
	h.store = testStore(t)
	direct := types.NewJID("620001", types.DefaultUserServer)
	deviceJID := direct
	deviceJID.Device = 17
	alias := types.NewJID("150001", types.HiddenUserServer)
	otherAlias := types.NewJID("150002", types.HiddenUserServer)
	otherPhone := types.NewJID("620002", types.DefaultUserServer)
	blank := types.NewJID("620003", types.DefaultUserServer)
	contacts := map[types.JID]types.ContactInfo{
		deviceJID:                                {FullName: "  Contact Primary  ", PushName: "Old push name"},
		alias:                                    {FullName: "Contact Alias"},
		otherAlias:                               {BusinessName: "Contact Business"},
		blank:                                    {PushName: " "},
		types.NewJID("12039", types.GroupServer): {FullName: "Contact Group"},
	}
	device := *waStore.NoopDevice
	device.Contacts = contactSyncSource{ContactStore: device.Contacts, contacts: contacts}
	device.LIDs = contactSyncLIDs{LIDStore: device.LIDs, phones: map[types.JID]types.JID{alias: direct, otherAlias: otherPhone}}
	h.setClient(whatsmeow.NewClient(&device, waLog.Noop))
	if err := h.store.UpsertContact(ctx, blank.String(), "Existing name"); err != nil {
		t.Fatal(err)
	}
	if err := h.store.StoreMessage(ctx, &MsgRow{ID: "old", ChatJID: direct.String(), Sender: direct.String(), Content: "Stored before connect"}); err != nil {
		t.Fatal(err)
	}
	unregister := h.Register(ctx)
	defer unregister()
	h.wa().DangerousInternals().DispatchEvent(&events.Connected{})
	if row, err := h.store.GetMessage(ctx, direct.String(), "old"); err != nil || row == nil || row.SenderName != "Contact Primary" {
		t.Fatalf("sender name was not populated after connect: %v, %v", row, err)
	}
	if got := h.store.GetSenderName(ctx, blank.String()); got != "Existing name" {
		t.Fatalf("blank contact replaced an existing name: %q", got)
	}
	results, err := h.store.SearchContacts(ctx, "Contact", nil)
	if err != nil || len(results) != 2 || results[0]["jid"] != otherPhone.String() || results[1]["jid"] != direct.String() {
		t.Fatalf("unexpected normalized contacts: %v, %v", results, err)
	}
	follower := testHandler(Config{ChatAllowlist: parseAllowlist(direct.String())})
	follower.store = h.store
	res, _, err := follower.toolSearchContacts(ctx, nil, searchContactsIn{Query: "Contact"})
	scoped := voiceToolResult(t, res, err)["contacts"].([]any)
	if len(scoped) != 1 || scoped[0].(map[string]any)["jid"] != direct.String() {
		t.Fatalf("contact search ignored follower scope: %v", scoped)
	}
	contacts[deviceJID] = types.ContactInfo{FirstName: "Contact Updated"}
	h.wa().DangerousInternals().DispatchEvent(&events.Connected{})
	if got := h.store.GetSenderName(ctx, direct.String()); got != "Contact Updated" {
		t.Fatalf("reconnect did not refresh the contact name: %q", got)
	}
}
