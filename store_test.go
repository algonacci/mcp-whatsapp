package main

import (
	"context"
	"testing"
)

func testStore(t *testing.T) *Store {
	t.Helper()
	s, err := OpenStore(t.TempDir())
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func seedMessages(t *testing.T, s *Store) {
	t.Helper()
	ctx := context.Background()
	seed := []*MsgRow{
		{ID: "m1", ChatJID: "628120001@s.whatsapp.net", Sender: "628120001@s.whatsapp.net", Content: "halo apa kabar", Timestamp: 100, MessageType: "text"},
		{ID: "m2", ChatJID: "628120001@s.whatsapp.net", Sender: "628120002@s.whatsapp.net", Content: "baik, lagi riset MCP", Timestamp: 200, MessageType: "text", IsFromMe: true},
		{ID: "m3", ChatJID: "628120001@s.whatsapp.net", Sender: "628120001@s.whatsapp.net", Content: "mantap", Timestamp: 300, MessageType: "text"},
		{ID: "g1", ChatJID: "12039@g.us", Sender: "628120001@s.whatsapp.net", Content: "rapat jam 8 ya", Timestamp: 250, MessageType: "text"},
	}
	for _, m := range seed {
		if err := s.StoreMessage(ctx, m); err != nil {
			t.Fatalf("StoreMessage(%s): %v", m.ID, err)
		}
	}
	if err := s.UpsertChat(ctx, "628120001@s.whatsapp.net", "Budi", 300); err != nil {
		t.Fatal(err)
	}
	if err := s.UpsertChat(ctx, "12039@g.us", "Grup Riset", 250); err != nil {
		t.Fatal(err)
	}
	if err := s.UpsertContact(ctx, "628120001@s.whatsapp.net", "Budi"); err != nil {
		t.Fatal(err)
	}
}

// TestLastMessageJoinRowid verifies the last message per chat comes from the
// rowid subquery, not timestamp equality (upstream #282 duplicated/dropped rows
// when several messages shared a timestamp).
func TestLastMessageJoinRowid(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	seedMessages(t, s)

	// Two messages in the same chat with identical timestamps: the last-message
	// join must return exactly one row per chat, not duplicate chat rows.
	if err := s.StoreMessage(ctx, &MsgRow{ID: "m4", ChatJID: "628120001@s.whatsapp.net", Sender: "628120001@s.whatsapp.net", Content: "sama detik", Timestamp: 300, MessageType: "text"}); err != nil {
		t.Fatal(err)
	}

	chats, err := s.ListChats(ctx, "", 20, 0, true, "last_active")
	if err != nil {
		t.Fatal(err)
	}
	if len(chats) != 2 {
		t.Fatalf("expected 2 chats, got %d: %v", len(chats), chats)
	}
	for _, c := range chats {
		lm := c["last_message"].(map[string]any)
		if lm["id"] == nil || lm["id"].(string) == "" {
			t.Fatalf("chat %s has no last message: %v", c["jid"], c)
		}
	}
	// Newest activity first.
	if chats[0]["jid"] != "628120001@s.whatsapp.net" {
		t.Fatalf("chat order wrong: %v", chats[0]["jid"])
	}
}

// TestFTSSearch verifies full-text content search with prefix matching.
func TestFTSSearch(t *testing.T) {
	s := testStore(t)
	seedMessages(t, s)

	rows, err := s.ListMessages(context.Background(), "", "", "", "", "riset", 20, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].ID != "m2" {
		t.Fatalf("FTS search results wrong: %+v", rows)
	}

	// Prefix search.
	rows, err = s.ListMessages(context.Background(), "", "", "", "", "halo", 20, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].ID != "m1" {
		t.Fatalf("FTS prefix search wrong: %+v", rows)
	}
}

// TestMessageEditAndDelete verifies edit updates and revoke flags.
func TestMessageEditAndDelete(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	seedMessages(t, s)

	ok, err := s.ApplyEdit(ctx, "628120001@s.whatsapp.net", "m1", "halo (edited)", 999)
	if err != nil || !ok {
		t.Fatalf("ApplyEdit: ok=%v err=%v", ok, err)
	}
	m, _ := s.GetMessage(ctx, "628120001@s.whatsapp.net", "m1")
	if m.Content != "halo (edited)" || !m.Edited {
		t.Fatalf("edit not applied: %+v", m)
	}
	// FTS must reflect the new content.
	rows, _ := s.ListMessages(ctx, "", "", "", "", "edited", 20, 0)
	if len(rows) != 1 {
		t.Fatalf("FTS did not update on edit: %+v", rows)
	}

	ok, _ = s.MarkDeleted(ctx, "628120001@s.whatsapp.net", "m2", true)
	if !ok {
		t.Fatal("MarkDeleted returned false")
	}
	m, _ = s.GetMessage(ctx, "628120001@s.whatsapp.net", "m2")
	if !m.Deleted || m.Content != "" {
		t.Fatalf("delete not applied: %+v", m)
	}
}

// TestListMessagesFilters verifies sender/chat/pagination behavior.
func TestListMessagesFilters(t *testing.T) {
	s := testStore(t)
	seedMessages(t, s)
	ctx := context.Background()

	rows, err := s.ListMessages(ctx, "", "", "628120001", "", "", 20, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 3 { // m1, m3, g1
		t.Fatalf("sender filter wrong: %+v", rows)
	}
	rows, err = s.ListMessages(ctx, "", "", "", "12039@g.us", "", 20, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].ID != "g1" {
		t.Fatalf("chat filter wrong: %+v", rows)
	}
	// Negative/zero limits must clamp, not break.
	if _, err = s.ListMessages(ctx, "", "", "", "", "", -5, -3); err != nil {
		t.Fatalf("negative limit/page errored: %v", err)
	}
}

// TestReactionAndPollStored verifies non-text message types are stored instead
// of silently dropped (upstream #345/#401).
func TestReactionAndPollStored(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	if err := s.StoreMessage(ctx, &MsgRow{ID: "r1", ChatJID: "628120001@s.whatsapp.net", Sender: "628120001@s.whatsapp.net", Content: "Reacted with 👍", MessageType: "reaction", QuotedID: "m1", Timestamp: 400}); err != nil {
		t.Fatal(err)
	}
	rows, err := s.ListMessages(ctx, "", "", "", "", "", 20, 0)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, r := range rows {
		if r.ID == "r1" && r.MessageType == "reaction" {
			found = true
		}
	}
	if !found {
		t.Fatalf("reaction message was dropped: %+v", rows)
	}
}

// TestContactSearch verifies contact lookup.
func TestContactSearch(t *testing.T) {
	s := testStore(t)
	seedMessages(t, s)
	contacts, err := s.SearchContacts(context.Background(), "Budi")
	if err != nil {
		t.Fatal(err)
	}
	if len(contacts) != 1 || contacts[0]["phone_number"] != "628120001" {
		t.Fatalf("contact search wrong: %v", contacts)
	}
}

// TestContactChats verifies chats involving a contact are listed once.
func TestContactChats(t *testing.T) {
	s := testStore(t)
	seedMessages(t, s)
	chats, err := s.GetContactChats(context.Background(), "628120001@s.whatsapp.net", 20, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(chats) != 2 {
		t.Fatalf("expected direct chat + group, got %d: %v", len(chats), chats)
	}
	seen := map[string]bool{}
	for _, c := range chats {
		jid := c["jid"].(string)
		if seen[jid] {
			t.Fatalf("duplicate chat row for %s", jid)
		}
		seen[jid] = true
	}
}

func TestSanitizeFTS(t *testing.T) {
	got := sanitizeFTS(`hello "world" (test) AND :foo`)
	want := `"hello"* "world"* "test"* "AND"* "foo"*`
	if got != want {
		t.Fatalf("sanitizeFTS = %q, want %q", got, want)
	}
}

// TestSenderNameJoin verifies sender display names come from the contacts
// table without extra per-message lookups.
func TestSenderNameJoin(t *testing.T) {
	s := testStore(t)
	seedMessages(t, s)
	rows, err := s.ListMessages(context.Background(), "", "", "", "12039@g.us", "", 20, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 {
		t.Fatalf("expected 1 message, got %d", len(rows))
	}
	if rows[0].SenderName != "Budi" {
		t.Fatalf("sender_name = %q, want Budi", rows[0].SenderName)
	}
	if m, _ := s.GetMessage(context.Background(), "12039@g.us", "g1"); m.SenderName != "Budi" {
		t.Fatalf("GetMessage sender_name = %q", m.SenderName)
	}
}
