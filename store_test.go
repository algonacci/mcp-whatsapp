package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	mcp "github.com/modelcontextprotocol/go-sdk/mcp"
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

// TestOpenStoreReadOnly verifies the offline surface: it opens an existing
// store read-only, refuses a missing database, and rejects writes.
func TestOpenStoreReadOnly(t *testing.T) {
	dir := t.TempDir()
	s, err := OpenStore(dir)
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	t.Cleanup(func() { s.Close() })
	seedMessages(t, s)

	ro, err := OpenStoreReadOnly(dir)
	if err != nil {
		t.Fatalf("OpenStoreReadOnly: %v", err)
	}
	defer ro.Close()

	// Content is required so StoreMessage does not drop the row before any
	// SQL runs (textless rows short-circuit by design).
	if err := ro.StoreMessage(context.Background(), &MsgRow{ID: "x", ChatJID: "c", Timestamp: 1, MessageType: "text", Content: "harusnya gagal"}); err == nil {
		t.Fatal("write through read-only store unexpectedly succeeded")
	}

	if _, err := OpenStoreReadOnly(t.TempDir()); err == nil {
		t.Fatal("expected error for missing message database")
	}
}

// TestListDigestMessages verifies chronological scoped reads with deleted and
// textless rows excluded, plus after/before/query filters and paging.
func TestListDigestMessages(t *testing.T) {
	s := testStore(t)
	seedMessages(t, s)
	ctx := context.Background()

	// Deleted rows, media rows without text, and captioned media rows.
	for _, m := range []*MsgRow{
		{ID: "del", ChatJID: "628120001@s.whatsapp.net", Sender: "628120001@s.whatsapp.net", Content: "dihapus", Timestamp: 150, MessageType: "text", Deleted: true},
		{ID: "img", ChatJID: "628120001@s.whatsapp.net", Sender: "628120001@s.whatsapp.net", Timestamp: 160, MessageType: "image", MediaType: "image"},
		{ID: "imgcap", ChatJID: "628120001@s.whatsapp.net", Sender: "628120001@s.whatsapp.net", Caption: "foto kucing", Timestamp: 170, MessageType: "image", MediaType: "image"},
	} {
		if err := s.StoreMessage(ctx, m); err != nil {
			t.Fatalf("StoreMessage(%s): %v", m.ID, err)
		}
	}

	chat := "628120001@s.whatsapp.net"
	rows, err := s.ListDigestMessages(ctx, chat, "", "", "", 50, 0)
	if err != nil {
		t.Fatal(err)
	}
	ids := make([]string, 0, len(rows))
	for _, m := range rows {
		ids = append(ids, m.ID)
	}
	idsStr := strings.Join(ids, ",")
	// Chronological: m1(100), imgcap(170), m2(200), m3(300). Deleted and
	// textless rows are excluded.
	if idsStr != "m1,imgcap,m2,m3" {
		t.Fatalf("digest rows = %v, want [m1 imgcap m2 m3]", ids)
	}

	// after filter: strictly after unix 120 → imgcap(170), m2(200), m3(300).
	rows, err = s.ListDigestMessages(ctx, chat, "1970-01-01T00:02:00Z", "", "", 50, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 3 || rows[0].ID != "imgcap" {
		t.Fatalf("after filter rows = %v", rows)
	}

	// before filter: strictly before unix 180.
	rows, err = s.ListDigestMessages(ctx, chat, "", "1970-01-01T00:03:00Z", "", 50, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 || rows[1].ID != "imgcap" {
		t.Fatalf("before filter rows = %v", ids)
	}

	// Content query via FTS.
	rows, err = s.ListDigestMessages(ctx, chat, "", "", "riset", 50, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].ID != "m2" {
		t.Fatalf("query rows = %v", ids)
	}

	// Paging: limit 2, page 1 → m2(200), m3(300).
	rows, err = s.ListDigestMessages(ctx, chat, "", "", "", 2, 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 || rows[0].ID != "m2" || rows[1].ID != "m3" {
		t.Fatalf("page 1 rows = %v", rows)
	}
}

// TestChatStats verifies the digest count/latest-timestamp summary.
func TestChatStats(t *testing.T) {
	s := testStore(t)
	seedMessages(t, s)

	count, latest, err := s.ChatStats(context.Background(), "628120001@s.whatsapp.net")
	if err != nil {
		t.Fatal(err)
	}
	if count != 3 || latest != 300 {
		t.Fatalf("ChatStats = (%d, %d), want (3, 300)", count, latest)
	}
}

// TestNewDigestScope verifies scope normalization: phone numbers become user
// JIDs, device parts are stripped, garbage is rejected.
func TestNewDigestScope(t *testing.T) {
	s := testStore(t)

	cases := []struct {
		in   string
		want string
	}{
		{"628120001", "628120001@s.whatsapp.net"},
		{"+628120001", "628120001@s.whatsapp.net"},
		{"12039@g.us", "12039@g.us"},
		{"628120001.0:11@s.whatsapp.net", "628120001@s.whatsapp.net"},
	}
	for _, c := range cases {
		scope, err := newDigestScope(s, Config{}, c.in)
		if err != nil {
			t.Fatalf("newDigestScope(%q): %v", c.in, err)
		}
		if scope.jid != c.want {
			t.Fatalf("newDigestScope(%q) = %q, want %q", c.in, scope.jid, c.want)
		}
	}
	for _, bad := range []string{"", "grup-tanpa-server", "@g.us"} {
		if _, err := newDigestScope(s, Config{}, bad); err == nil {
			t.Fatalf("newDigestScope(%q) unexpectedly succeeded", bad)
		}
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
	contacts, err := s.SearchContacts(context.Background(), "Budi", nil)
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

func ids(rows []*MsgRow) string {
	out := make([]string, 0, len(rows))
	for _, m := range rows {
		out = append(out, m.ID)
	}
	return strings.Join(out, ",")
}

// Regression: FTS joins referenced ambiguous columns, so every search silently
// fell back to a substring LIKE that also treated % and _ as wildcards.
func TestSearchUsesTokenPrefixNotSubstring(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	chat := "628120009@s.whatsapp.net"
	for _, m := range []*MsgRow{
		{ID: "hit", ChatJID: chat, Sender: chat, Content: "risetnya jalan", Timestamp: 10, MessageType: "text"},
		{ID: "mid", ChatJID: chat, Sender: chat, Content: "pariset", Timestamp: 20, MessageType: "text"},
		{ID: "pct", ChatJID: chat, Sender: chat, Content: "diskon 50% hari ini", Timestamp: 30, MessageType: "text"},
	} {
		if err := s.StoreMessage(ctx, m); err != nil {
			t.Fatal(err)
		}
	}
	rows, err := s.ListDigestMessages(ctx, chat, "", "", "riset", 50, 0)
	if err != nil || ids(rows) != "hit" {
		t.Fatalf("digest search = %q, %v; want hit", ids(rows), err)
	}
	rows, err = s.ListMessages(ctx, "", "", "", chat, "riset", 50, 0)
	if err != nil || ids(rows) != "hit" {
		t.Fatalf("list search = %q, %v; want hit", ids(rows), err)
	}
	if got := likeContains("50%_"); got != `%50\%\_%` {
		t.Fatalf("likeContains = %q", got)
	}
}

// Deleted neighbours must not leak captions, and rows sharing the anchor's
// second must not disappear from context.
func TestDigestNeighbors(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	chat := "628120010@s.whatsapp.net"
	for _, m := range []*MsgRow{
		{ID: "a", ChatJID: chat, Sender: chat, Content: "a", Timestamp: 100, MessageType: "text"},
		{ID: "gone", ChatJID: chat, Sender: chat, Caption: "rahasia", Timestamp: 100, MessageType: "image", MediaType: "image", Deleted: true},
		{ID: "b", ChatJID: chat, Sender: chat, Content: "b", Timestamp: 100, MessageType: "text"},
		{ID: "c", ChatJID: chat, Sender: chat, Content: "c", Timestamp: 100, MessageType: "text"},
		{ID: "d", ChatJID: chat, Sender: chat, Content: "d", Timestamp: 200, MessageType: "text"},
	} {
		if err := s.StoreMessage(ctx, m); err != nil {
			t.Fatal(err)
		}
	}
	before, err := s.DigestNeighbors(ctx, chat, "b", true, 5)
	if err != nil || ids(before) != "a" {
		t.Fatalf("before = %q, %v; want a", ids(before), err)
	}
	after, err := s.DigestNeighbors(ctx, chat, "b", false, 5)
	if err != nil || ids(after) != "c,d" {
		t.Fatalf("after = %q, %v; want c,d", ids(after), err)
	}
}

// URI delimiters in the store path must not drop mode=ro or redirect the open.
func TestOpenStoreReadOnlyEscapesPath(t *testing.T) {
	parent := t.TempDir()
	name := "a#b?c%41"
	if runtime.GOOS == "windows" {
		name = "a#b%41" // ? is not a valid Windows path character
	}
	dir := filepath.Join(parent, name)
	s, err := OpenStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	seedMessages(t, s)
	s.Close()

	ro, err := OpenStoreReadOnly(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer ro.Close()
	if n, _, err := ro.ChatStats(context.Background(), "628120001@s.whatsapp.net"); err != nil || n != 3 {
		t.Fatalf("ChatStats = %d, %v; want 3 rows from the real store", n, err)
	}
	if _, err := ro.db.Exec(`CREATE TABLE evil(x)`); err == nil {
		t.Fatal("write through read-only store unexpectedly succeeded")
	}
	ents, _ := os.ReadDir(parent)
	if len(ents) != 1 {
		t.Fatalf("unexpected files beside the store dir: %v", ents)
	}
}

func TestDigestScopeHonorsChatAllowlist(t *testing.T) {
	s := testStore(t)
	cfg := Config{ChatAllowlist: parseAllowlist("628120001")}
	if _, err := newDigestScope(s, cfg, "628120001"); err != nil {
		t.Fatalf("allowed chat refused: %v", err)
	}
	if _, err := newDigestScope(s, cfg, "628120002"); err == nil {
		t.Fatal("chat outside MCP_WHATSAPP_CHAT_ALLOWLIST was accepted")
	}
}

// A revoked message must not come back through the quote of a surviving reply,
// and an explicit zero context count means none.
func TestDigestHidesRevokedQuotesAndHonorsZero(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	chat := "120363000000000001@g.us"
	u := "628120011@s.whatsapp.net"
	for _, m := range []*MsgRow{
		{ID: "orig", ChatJID: chat, Sender: u, Content: "rahasia", Timestamp: 10, MessageType: "text", Deleted: true},
		{ID: "kept", ChatJID: chat, Sender: u, Content: "masih ada", Timestamp: 20, MessageType: "text"},
		{ID: "r1", ChatJID: chat, Sender: u, Content: "balas", Timestamp: 30, MessageType: "text", QuotedID: "orig", QuotedText: "rahasia"},
		{ID: "r2", ChatJID: chat, Sender: u, Content: "balas lagi", Timestamp: 40, MessageType: "text", QuotedID: "kept", QuotedText: "masih ada"},
	} {
		if err := s.StoreMessage(ctx, m); err != nil {
			t.Fatal(err)
		}
	}
	d := &digestScope{store: s, jid: chat}
	rows, err := s.ListDigestMessages(ctx, chat, "", "", "", 50, 0)
	if err != nil {
		t.Fatal(err)
	}
	out, err := d.render(ctx, rows)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range out {
		if m["id"] == "r1" && m["quoted_text"] != nil {
			t.Fatalf("revoked quote leaked: %v", m["quoted_text"])
		}
		if m["id"] == "r2" && m["quoted_text"] != "masih ada" {
			t.Fatalf("quote of a surviving message was dropped: %v", m)
		}
	}

	zero := 0
	res, _, err := d.toolGetContext(ctx, nil, digestContextIn{MessageID: "r1", Before: &zero, After: &zero})
	if err != nil || res.IsError {
		t.Fatalf("get_context: %v %v", err, res)
	}
	var got struct{ Messages []map[string]any }
	if err := json.Unmarshal([]byte(res.Content[0].(*mcp.TextContent).Text), &got); err != nil {
		t.Fatal(err)
	}
	if len(got.Messages) != 1 || got.Messages[0]["id"] != "r1" {
		t.Fatalf("zero context returned %d messages", len(got.Messages))
	}
}
