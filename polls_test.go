package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"testing"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/types"
)

func TestPollTallyReplacesVotesWithoutExposingVoters(t *testing.T) {
	ctx := context.Background()
	h := testHandler(Config{})
	h.store = testStore(t)
	chat := "1234@g.us"
	if _, _, _, err := validatePoll("question", []string{"yes", "YES"}, 1); err == nil {
		t.Fatal("duplicate options accepted")
	}
	if err := h.store.StoreMessage(ctx, &MsgRow{ChatJID: chat, ID: "poll", MessageType: "poll"}); err != nil {
		t.Fatal(err)
	}
	msg := (*whatsmeow.Client)(nil).BuildPollCreation("question", []string{"yes", "no"}, 1)
	if err := h.store.recordPoll(ctx, chat, "poll", msg.GetPollCreationMessage()); err != nil {
		t.Fatal(err)
	}
	choice := func(label string) []byte {
		hash := sha256.Sum256([]byte(label))
		out, _ := json.Marshal([]string{hex.EncodeToString(hash[:])})
		return out
	}
	for i, vote := range []struct {
		voter, id string
		seq       int64
		choices   []byte
	}{{"private-voter", "a", 100, choice("yes")}, {"private-voter", "b", 300, choice("no")}, {"private-voter", "late", 200, choice("yes")}, {"unreadable", "c", 100, nil}, {"withdrawn", "d", 100, choice("yes")}, {"withdrawn", "e", 101, []byte("[]")}} {
		if err := h.store.recordPollVote(ctx, chat, "poll", vote.voter, vote.id, vote.seq, vote.choices); err != nil {
			t.Fatalf("vote %d: %v", i, err)
		}
	}
	res, _, err := h.toolPollTally(ctx, nil, pollTallyIn{ChatJID: chat, MessageID: "poll"})
	out := voiceToolResult(t, res, err)
	options := out["options"].([]any)
	if out["unknown_votes"] != float64(1) || options[0].(map[string]any)["votes"] != float64(0) || options[1].(map[string]any)["votes"] != float64(1) {
		t.Fatalf("unexpected tally: %v", out)
	}
	if _, ok := out["voters"]; ok {
		t.Fatal("tally exposes voter identities")
	}
	h.cfg.ChatAllowlist = map[string]bool{"different": true}
	if h.cfg.authorizeAdvanced(types.NewJID("1234", types.GroupServer)) == nil {
		t.Fatal("poll send bypassed permissions")
	}
}
