package main

import (
	"context"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"go.mau.fi/whatsmeow"
	waStore "go.mau.fi/whatsmeow/store"
	"go.mau.fi/whatsmeow/types"
	waLog "go.mau.fi/whatsmeow/util/log"
)

type groupTestNet struct {
	fakeNet
	info          *types.GroupInfo
	reads, writes int
}

func (n *groupTestNet) GetGroupInfo(context.Context, types.JID) (*types.GroupInfo, error) {
	n.reads++
	return n.info, nil
}
func (n *groupTestNet) SetGroupName(context.Context, types.JID, string) error { n.writes++; return nil }
func (n *groupTestNet) SetGroupTopic(context.Context, types.JID, string, string, string) error {
	n.writes++
	return nil
}
func (n *groupTestNet) LeaveGroup(context.Context, types.JID) error { n.writes++; return nil }
func (n *groupTestNet) UpdateGroupParticipants(_ context.Context, _ types.JID, p []types.JID, _ whatsmeow.ParticipantChange) ([]types.GroupParticipant, error) {
	n.writes++
	return []types.GroupParticipant{{JID: p[0]}, {JID: p[1], Error: 403}}, nil
}

func TestGroupCacheAndHostApproval(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	group := types.NewJID("1234", types.GroupServer)
	own := types.NewJID("6281", types.DefaultUserServer)
	allow := map[string]bool{group.User: true}
	h := testHandler(Config{Advanced: true, Profile: "work", ChatAllowlist: allow, Allowlist: allow})
	h.store = testStore(t)
	device := *waStore.NoopDevice
	device.ID = &own
	h.setClient(whatsmeow.NewClient(&device, waLog.Noop))
	n := &groupTestNet{fakeNet: fakeNet{connected: true}, info: &types.GroupInfo{JID: group, Participants: []types.GroupParticipant{{JID: own, IsAdmin: true}}}}
	h.setNet(n)
	res, _, err := h.toolGetGroupInfo(ctx, nil, groupInfoIn{GroupJID: group.String()})
	if got := voiceToolResult(t, res, err)["cached"]; got != false || n.reads != 0 {
		t.Fatal("cache miss triggered a WhatsApp request")
	}
	if _, err := h.requestAdvanced(ctx, advancedRequest{Action: "refresh_group", Chat: group}); err != nil {
		t.Fatal(err)
	}
	res, _, err = h.toolGetGroupInfo(ctx, nil, groupInfoIn{GroupJID: group.String()})
	if got := voiceToolResult(t, res, err)["cached"]; got != true || n.reads != 1 {
		t.Fatal("cached read used a second network call")
	}
	if _, err := h.requestAdvanced(ctx, advancedRequest{Action: "rename", Chat: group, Text: "no grant"}); err == nil || n.writes != 0 {
		t.Fatal("admin action ignored confirmation")
	}

	appr := false
	server := mcp.NewServer(&mcp.Implementation{Name: "groups-test"}, nil)
	h.RegisterTools(server)
	ct, st := mcp.NewInMemoryTransports()
	ss, err := server.Connect(ctx, st, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ss.Close()
	client := mcp.NewClient(&mcp.Implementation{Name: "test-host"}, &mcp.ClientOptions{ElicitationHandler: func(_ context.Context, _ *mcp.ElicitRequest) (*mcp.ElicitResult, error) {
		return &mcp.ElicitResult{Action: "accept", Content: map[string]any{"approve": appr}}, nil
	}})
	cs, err := client.Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer cs.Close()
	params := &mcp.CallToolParams{Name: "manage_group", Arguments: map[string]any{"group_jid": group.String(), "action": "remove", "participants": []string{"111@s.whatsapp.net", "222@s.whatsapp.net"}}}
	if _, err := cs.CallTool(ctx, params); err != nil || n.writes != 0 {
		t.Fatal("declined host confirmation attempted a mutation")
	}
	appr = true
	res, err = cs.CallTool(ctx, params)
	if out := voiceToolResult(t, res, err); out["status"] != "partial" || n.writes != 1 || n.reads != 1 {
		t.Fatalf("unexpected partial status: %v", out)
	}
}
