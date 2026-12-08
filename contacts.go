package main

import (
	"context"
	"strings"

	waStore "go.mau.fi/whatsmeow/store"
	"go.mau.fi/whatsmeow/types"
)

func contactDisplayName(contact types.ContactInfo) string {
	for _, candidate := range []string{contact.FullName, contact.FirstName, contact.BusinessName, contact.PushName} {
		if name := strings.TrimSpace(candidate); name != "" {
			return name
		}
	}
	return ""
}

func (h *Handler) syncContacts(ctx context.Context, device *waStore.Device) error {
	if device == nil || device.Contacts == nil {
		return nil
	}
	contacts, err := device.Contacts.GetAllContacts(ctx)
	if err != nil {
		return err
	}
	names := make(map[string]string, len(contacts))
	for jid, contact := range contacts {
		if jid.Server != types.DefaultUserServer && jid.Server != types.HiddenUserServer {
			continue
		}
		name := contactDisplayName(contact)
		if jid.User == "" || name == "" {
			continue
		}
		canonical := h.resolvePN(ctx, jid, types.EmptyJID)
		// A phone-number contact takes precedence over a name for its LID alias.
		if names[canonical] == "" || jid.Server == types.DefaultUserServer {
			names[canonical] = name
		}
	}
	return h.store.syncContactNames(ctx, names)
}
