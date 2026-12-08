package main

import (
	"context"
	"path/filepath"
	"testing"
)

func TestProfileStoreIsolation(t *testing.T) {
	base := Config{StoreDir: shortTempDir(t)}
	work, command, err := selectProfile(base, []string{"--profile", "work", "pair"})
	if err != nil || len(command) != 1 || command[0] != "pair" {
		t.Fatalf("pair profile: %v %v", command, err)
	}
	digest, _, err := selectProfile(base, []string{"--profile=work", "digest", "--chat", "123"})
	if err != nil || digest.StoreDir != work.StoreDir {
		t.Fatalf("digest profile: %+v %v", digest, err)
	}
	private, _, err := selectProfile(base, []string{"--profile", "private"})
	if err != nil || private.StoreDir == work.StoreDir || storeRolePaths(private.StoreDir).lock == storeRolePaths(work.StoreDir).lock {
		t.Fatal("profiles share a store or lock")
	}
	legacy, _, err := selectProfile(base, []string{"pair"})
	if err != nil || legacy.StoreDir != base.StoreDir || work.StoreDir != filepath.Join(base.StoreDir, "profiles", "p-work") {
		t.Fatal("legacy path or named path changed")
	}
	for _, name := range []string{"", "..", "../private", "Work", `a\b`, "x:ads"} {
		if _, _, err := selectProfile(base, []string{"--profile=" + name}); err == nil {
			t.Fatalf("profile %q accepted", name)
		}
	}
	ws, err := OpenStore(work.StoreDir)
	if err != nil {
		t.Fatal(err)
	}
	defer ws.Close()
	ps, err := OpenStore(private.StoreDir)
	if err != nil {
		t.Fatal(err)
	}
	defer ps.Close()
	ctx := context.Background()
	if err := ws.StoreMessage(ctx, &MsgRow{ChatJID: "123@s.whatsapp.net", ID: "x", Content: "work"}); err != nil {
		t.Fatal(err)
	}
	if msg, err := ps.GetMessage(ctx, "123@s.whatsapp.net", "x"); err != nil || msg != nil {
		t.Fatal("message crossed profile boundary")
	}
}
