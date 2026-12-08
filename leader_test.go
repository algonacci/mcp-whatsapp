package main

import (
	"bufio"
	"context"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"go.mau.fi/whatsmeow"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"google.golang.org/protobuf/proto"
)

type fakeNet struct {
	offlineNet
	connected bool
	sends     atomic.Int32
	uploads   atomic.Int32
}

func (f *fakeNet) IsConnected() bool { return f.connected }
func (f *fakeNet) Upload(context.Context, []byte, whatsmeow.MediaType) (whatsmeow.UploadResponse, error) {
	f.uploads.Add(1)
	return whatsmeow.UploadResponse{URL: "u"}, nil
}
func (f *fakeNet) SendMessage(_ context.Context, to types.JID, _ *waE2E.Message, _ ...whatsmeow.SendRequestExtra) (whatsmeow.SendResponse, error) {
	n := f.sends.Add(1)
	return whatsmeow.SendResponse{ID: types.MessageID("S" + string(rune('0'+n))), Timestamp: time.Unix(1700000000, 0)}, nil
}

func testHandler(cfg Config) *Handler {
	return &Handler{cfg: cfg, log: newStderrLogger("test", false)}
}

func shortTempDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "mwa")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	return dir
}

// leaderWithSocket serves forwarded calls for followers from a fake connection.
func leaderWithSocket(t *testing.T, cfg Config) (*Handler, *fakeNet, string) {
	t.Helper()
	dir := shortTempDir(t)
	h := testHandler(cfg)
	f := &fakeNet{connected: true}
	h.setNet(f)
	sock := filepath.Join(dir, "leader.sock")
	ln, err := listenLeader(sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go (&rpcServer{h: h, seen: map[string]*rpcEntry{}}).serve(ln)
	return h, f, sock
}

var anyRecipient = types.NewJID("628120001", types.DefaultUserServer)

// WA-SINGLE-001, 009, 010: one connection per store, exactly one takeover,
// spaced connects, and only leaders register WhatsApp event handlers.
func TestLeaderElectionAndTakeover(t *testing.T) {
	dir := shortTempDir(t)
	p := storeRolePaths(dir)
	rc := roleConfig{minConnectGap: 400 * time.Millisecond, jitter: func() time.Duration { return 20 * time.Millisecond }}

	var active, maxActive, connects, registers atomic.Int32
	var mu sync.Mutex
	var connectTimes []time.Time
	hooks := func() leaderHooks {
		return leaderHooks{
			reload: func() {},
			local:  func() waNet { return &fakeNet{connected: true} },
			paired: func() bool { return true },
			connect: func() error {
				mu.Lock()
				connectTimes = append(connectTimes, time.Now())
				mu.Unlock()
				connects.Add(1)
				if n := active.Add(1); n > maxActive.Load() {
					maxActive.Store(n)
				}
				return nil
			},
			register: func(context.Context) func() {
				registers.Add(1)
				return func() {}
			},
			stop: func() { active.Add(-1) },
		}
	}
	start := func() (context.CancelFunc, chan struct{}) {
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		h := testHandler(Config{})
		go func() { defer close(done); h.runRole(ctx, p, rc, hooks()) }()
		return cancel, done
	}
	waitFor := func(cond func() bool, what string) {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for !cond() {
			if time.Now().After(deadline) {
				t.Fatalf("timeout waiting for %s", what)
			}
			time.Sleep(10 * time.Millisecond)
		}
	}

	stop1, done1 := start()
	waitFor(func() bool { return connects.Load() == 1 }, "first leader")
	stop2, done2 := start()
	stop3, done3 := start()
	time.Sleep(300 * time.Millisecond)
	if connects.Load() != 1 || registers.Load() != 1 {
		t.Fatalf("followers connected: connects=%d registers=%d", connects.Load(), registers.Load())
	}

	stop1()
	<-done1
	waitFor(func() bool { return connects.Load() == 2 }, "takeover")
	time.Sleep(300 * time.Millisecond)
	if connects.Load() != 2 || registers.Load() != 2 {
		t.Fatalf("takeover count: connects=%d registers=%d, want 2", connects.Load(), registers.Load())
	}
	if maxActive.Load() != 1 {
		t.Fatalf("%d connections were active at once", maxActive.Load())
	}
	mu.Lock()
	gap := connectTimes[1].Sub(connectTimes[0])
	mu.Unlock()
	if gap < rc.minConnectGap {
		t.Fatalf("connects %s apart, want >= %s", gap, rc.minConnectGap)
	}
	stop2()
	stop3()
	<-done2
	<-done3
}

// WA-SINGLE-003: a SIGKILLed lock holder leaves no stale lock.
func TestLockReleasedWhenHolderIsKilled(t *testing.T) {
	if path := os.Getenv("MWA_LOCK_HELPER"); path != "" {
		if _, err := tryLockFile(path); err != nil {
			os.Exit(3)
		}
		os.Stdout.WriteString("locked\n")
		time.Sleep(time.Minute)
		os.Exit(0)
	}
	path := filepath.Join(t.TempDir(), "leader.lock")
	cmd := exec.Command(os.Args[0], "-test.run=^TestLockReleasedWhenHolderIsKilled$")
	cmd.Env = append(os.Environ(), "MWA_LOCK_HELPER="+path)
	out, _ := cmd.StdoutPipe()
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	if line, _ := bufio.NewReader(out).ReadString('\n'); line != "locked\n" {
		t.Fatalf("helper did not lock: %q", line)
	}
	if _, err := tryLockFile(path); !errors.Is(err, errLocked) {
		t.Fatalf("lock held by helper was acquirable: %v", err)
	}
	_ = cmd.Process.Kill()
	_ = cmd.Wait()
	f, err := tryLockFile(path)
	if err != nil {
		t.Fatalf("lock still held after SIGKILL: %v", err)
	}
	f.Close()
}

// WA-SINGLE-004: the send budget is shared by every process of the store.
func TestSendBudgetIsGlobal(t *testing.T) {
	_, fake, sock := leaderWithSocket(t, Config{MaxSendsPerMinute: 5})
	var ok atomic.Int32
	var wg sync.WaitGroup
	for range 3 {
		r := &remoteNet{sock: sock}
		for range 5 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				if _, err := r.SendMessage(context.Background(), anyRecipient, &waE2E.Message{Conversation: proto.String("x")}); err == nil {
					ok.Add(1)
				}
			}()
		}
	}
	wg.Wait()
	if ok.Load() != 5 || fake.sends.Load() != 5 {
		t.Fatalf("accepted=%d sent=%d, want 5", ok.Load(), fake.sends.Load())
	}
}

// The budget survives a takeover inside the same minute.
func TestSendBudgetPersistsAcrossLeaders(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sends.json")
	var a sendLimiter
	a.load(path)
	for range 3 {
		if !a.claim(3) {
			t.Fatal("budget refused early")
		}
	}
	var b sendLimiter
	b.load(path)
	if b.claim(3) {
		t.Fatal("new leader got a fresh budget within the same minute")
	}
}

// WA-SINGLE-005: a retried request runs once.
func TestForwardedSendRunsOnce(t *testing.T) {
	_, fake, sock := leaderWithSocket(t, Config{})
	r := &remoteNet{sock: sock}
	raw, _ := proto.Marshal(&waE2E.Message{Conversation: proto.String("x")})
	req := rpcRequest{ID: "fixed", Op: "send", To: anyRecipient, Message: raw}
	a, err := r.call(context.Background(), req, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	b, err := r.call(context.Background(), req, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if fake.sends.Load() != 1 || a.Send.ID != b.Send.ID {
		t.Fatalf("sends=%d ids %s/%s, want one send", fake.sends.Load(), a.Send.ID, b.Send.ID)
	}
}

// WA-SINGLE-006: a forwarded send needs both the follower's and the leader's OK.
func TestForwardedSendNeedsBothConfigs(t *testing.T) {
	cases := []struct {
		name             string
		follower, leader string
		wantSent         bool
	}{
		{"both allow", "", "", true},
		{"follower blocks", "629999", "", false},
		{"leader blocks", "", "629999", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, fake, sock := leaderWithSocket(t, Config{Allowlist: parseAllowlist(c.leader), MaxSendsPerMinute: -1})
			f := testHandler(Config{Allowlist: parseAllowlist(c.follower), MaxSendsPerMinute: -1})
			f.setNet(&remoteNet{sock: sock})
			if guard := f.guarded(anyRecipient.User); guard == "" {
				_, _ = f.net().SendMessage(context.Background(), anyRecipient, &waE2E.Message{Conversation: proto.String("x")})
			}
			if sent := fake.sends.Load() == 1; sent != c.wantSent {
				t.Fatalf("sent=%v, want %v", sent, c.wantSent)
			}
		})
	}
}

// WA-SINGLE-007: the socket is private to the user.
func TestLeaderSocketIsPrivate(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX permissions")
	}
	sock := filepath.Join(shortTempDir(t), "leader.sock")
	ln, err := listenLeader(sock)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	fi, err := os.Stat(sock)
	if err != nil || fi.Mode().Perm() != 0600 {
		t.Fatalf("socket mode %v, %v; want 0600", fi.Mode().Perm(), err)
	}
}

// WA-SINGLE-008: without a leader, reads still work and sends fail clearly.
func TestFollowerWithoutLeader(t *testing.T) {
	h := testHandler(Config{})
	h.store = testStore(t)
	h.setNet(&remoteNet{sock: filepath.Join(shortTempDir(t), "leader.sock")})
	if h.net().IsConnected() {
		t.Fatal("reported connected with no leader")
	}
	if _, err := h.net().SendMessage(context.Background(), anyRecipient, &waE2E.Message{}); !errors.Is(err, errNoLeader) {
		t.Fatalf("send error = %v, want errNoLeader", err)
	}
	res, _, err := h.toolListChats(context.Background(), nil, listChatsIn{})
	if err != nil || res.IsError {
		t.Fatalf("list_chats failed without a leader: %v %v", err, res)
	}
}

// WA-SINGLE-011: pair refuses while a server holds the session.
func TestPairRefusesWhileLeaderRuns(t *testing.T) {
	dir := t.TempDir()
	lock, err := tryLockFile(storeRolePaths(dir).lock)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	err = runPair(Config{StoreDir: dir}, nil, "")
	if err == nil || !strings.Contains(err.Error(), "holds the session") {
		t.Fatalf("pair error = %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "session.db")); err == nil {
		t.Fatal("pair opened the session store while locked")
	}
}

// WA-SINGLE-002: WhatsApp network calls go through h.net() (which is remote in
// followers), and Connect is only called by pairing and the leader hook.
func TestNetworkCallsOnlyThroughRole(t *testing.T) {
	network := map[string]bool{"SendMessage": true, "Upload": true, "Download": true, "MarkRead": true, "GetGroupInfo": true, "IsConnected": true}
	files, _ := filepath.Glob("*.go")
	fset := token.NewFileSet()
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(f, func(n ast.Node) bool {
			fn, ok := n.(*ast.FuncDecl)
			if !ok {
				return true
			}
			ast.Inspect(fn, func(n ast.Node) bool {
				sel, ok := n.(*ast.SelectorExpr)
				if !ok {
					return true
				}
				if inner, ok := sel.X.(*ast.SelectorExpr); ok && inner.Sel.Name == "client" && network[sel.Sel.Name] {
					t.Errorf("%s: %s calls client.%s directly", fset.Position(sel.Pos()), fn.Name.Name, sel.Sel.Name)
				}
				if call, ok := sel.X.(*ast.CallExpr); ok && network[sel.Sel.Name] {
					if f, ok := call.Fun.(*ast.SelectorExpr); ok && f.Sel.Name == "wa" {
						t.Errorf("%s: %s calls wa().%s directly", fset.Position(sel.Pos()), fn.Name.Name, sel.Sel.Name)
					}
				}
				if sel.Sel.Name == "Connect" && fn.Name.Name != "runPair" && fn.Name.Name != "runServe" {
					t.Errorf("%s: %s references Connect", fset.Position(sel.Pos()), fn.Name.Name)
				}
				return true
			})
			return false
		})
	}
}

// A server that loaded an unpaired device while pair held the lock must
// connect once pairing has finished and it becomes leader.
func TestLeaderReloadsDevicePairedMeanwhile(t *testing.T) {
	paired := false
	var connects atomic.Int32
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	h := testHandler(Config{})
	go func() {
		defer close(done)
		h.runRole(ctx, storeRolePaths(shortTempDir(t)), roleConfig{jitter: func() time.Duration { return time.Millisecond }}, leaderHooks{
			reload:   func() { paired = true },
			local:    func() waNet { return &fakeNet{} },
			paired:   func() bool { return paired },
			connect:  func() error { connects.Add(1); return nil },
			register: func(context.Context) func() { return func() {} },
			stop:     func() {},
		})
	}()
	deadline := time.Now().Add(3 * time.Second)
	for connects.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	<-done
	if connects.Load() != 1 {
		t.Fatalf("connects = %d, want 1 after reload found a paired device", connects.Load())
	}
}

// A send whose leader vanished mid-request is never retried: a new leader
// could not tell it already went out.
func TestSendIsNotRetriedAfterLeaderLoss(t *testing.T) {
	sock := filepath.Join(shortTempDir(t), "leader.sock")
	ln, err := listenLeader(sock)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	var accepted atomic.Int32
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			accepted.Add(1)
			bufio.NewReader(c).ReadString('\n')
			c.Close()
		}
	}()
	_, err = (&remoteNet{sock: sock}).SendMessage(context.Background(), anyRecipient, &waE2E.Message{Conversation: proto.String("x")})
	if err == nil || !strings.Contains(err.Error(), "may or may not") {
		t.Fatalf("err = %v", err)
	}
	time.Sleep(50 * time.Millisecond)
	if accepted.Load() != 1 {
		t.Fatalf("send delivered %d times, want 1", accepted.Load())
	}
}

// A forwarded download is resolved from the leader's own store and its chat
// allowlist; keys supplied by the follower are ignored.
func TestForwardedDownloadUsesLeaderStoreAndAllowlist(t *testing.T) {
	h, _, sock := leaderWithSocket(t, Config{ChatAllowlist: parseAllowlist("628120001")})
	h.store = testStore(t)
	r := &remoteNet{sock: sock}
	blocked := &MediaDownloader{ChatJID: "628120002@s.whatsapp.net", MsgID: "m", MediaKey: []byte("k")}
	if _, err := r.Download(context.Background(), blocked); err == nil || !strings.Contains(err.Error(), "not allowed") {
		t.Fatalf("blocked chat download err = %v", err)
	}
	unknown := &MediaDownloader{ChatJID: "628120001@s.whatsapp.net", MsgID: "nope", MediaKey: []byte("forged")}
	if _, err := r.Download(context.Background(), unknown); err == nil || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("unknown message download err = %v", err)
	}
}

// The leader applies its own chat allowlist to reactions, and checks the
// recipient and send budget before any media is uploaded.
func TestLeaderChecksReactionsAndUploads(t *testing.T) {
	_, fake, sock := leaderWithSocket(t, Config{ChatAllowlist: parseAllowlist("628120009"), Allowlist: parseAllowlist("628120001"), MaxSendsPerMinute: -1})
	r := &remoteNet{sock: sock}
	react := &waE2E.Message{ReactionMessage: &waE2E.ReactionMessage{Text: proto.String("👍")}}
	if _, err := r.SendMessage(context.Background(), anyRecipient, react); err == nil || !strings.Contains(err.Error(), "CHAT_ALLOWLIST") {
		t.Fatalf("reaction in blocked chat: %v", err)
	}
	if _, err := r.Upload(context.Background(), []byte("x"), whatsmeow.MediaImage); err == nil {
		t.Fatal("upload without recipient accepted")
	}
	other := types.NewJID("628120002", types.DefaultUserServer)
	if _, err := r.Upload(withRecipient(context.Background(), other), []byte("x"), whatsmeow.MediaImage); err == nil {
		t.Fatal("upload for a recipient outside the leader allowlist accepted")
	}
	if _, err := r.Upload(withRecipient(context.Background(), anyRecipient), []byte("x"), whatsmeow.MediaImage); err != nil {
		t.Fatalf("allowed upload: %v", err)
	}
	if fake.sends.Load() != 0 || fake.uploads.Load() != 1 {
		t.Fatalf("sends=%d uploads=%d, want 0 and 1", fake.sends.Load(), fake.uploads.Load())
	}
}

// Read results such as downloaded media are not kept in the dedup cache.
func TestReadsAreNotCached(t *testing.T) {
	s := &rpcServer{h: testHandler(Config{}), seen: map[string]*rpcEntry{}}
	s.h.setNet(&fakeNet{connected: true})
	s.once(rpcRequest{ID: "a", Op: "connected"})
	s.once(rpcRequest{ID: "b", Op: "download"})
	if len(s.seen) != 0 {
		t.Fatalf("cached %d read results", len(s.seen))
	}
}

// A send the leader refuses must not use up the shared budget.
func TestRefusedReactionKeepsBudget(t *testing.T) {
	_, fake, sock := leaderWithSocket(t, Config{ChatAllowlist: parseAllowlist("628120009"), MaxSendsPerMinute: 1})
	r := &remoteNet{sock: sock}
	react := &waE2E.Message{ReactionMessage: &waE2E.ReactionMessage{Text: proto.String("👍")}}
	_, _ = r.SendMessage(context.Background(), anyRecipient, react)
	if _, err := r.SendMessage(context.Background(), anyRecipient, &waE2E.Message{Conversation: proto.String("x")}); err != nil {
		t.Fatalf("send after refused reaction: %v", err)
	}
	if fake.sends.Load() != 1 {
		t.Fatalf("sends = %d", fake.sends.Load())
	}
}
