package main

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"go.mau.fi/whatsmeow"
	waE2E "go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"google.golang.org/protobuf/proto"
)

var (
	errLocked   = errors.New("store is locked by another process")
	errNoLeader = errors.New("no WhatsApp connection available")
)

// waNet is every call that reaches WhatsApp servers. The leader uses the real
// client; followers use remoteNet, so they never open a connection.
type waNet interface {
	IsConnected() bool
	SendMessage(ctx context.Context, to types.JID, message *waE2E.Message, extra ...whatsmeow.SendRequestExtra) (whatsmeow.SendResponse, error)
	Upload(ctx context.Context, plaintext []byte, appInfo whatsmeow.MediaType) (whatsmeow.UploadResponse, error)
	Download(ctx context.Context, msg whatsmeow.DownloadableMessage) ([]byte, error)
	MarkRead(ctx context.Context, ids []types.MessageID, timestamp time.Time, chat, sender types.JID, receiptTypeExtra ...types.ReceiptType) error
	GetGroupInfo(ctx context.Context, jid types.JID) (*types.GroupInfo, error)
}

type rolePaths struct{ lock, sock, sends string }

func storeRolePaths(dir string) rolePaths {
	return rolePaths{
		lock:  filepath.Join(dir, "leader.lock"),
		sock:  filepath.Join(dir, "leader.sock"),
		sends: filepath.Join(dir, "sends.json"),
	}
}

// roleConfig holds the leader election timings (shortened in tests).
type roleConfig struct {
	minConnectGap time.Duration
	jitter        func() time.Duration
}

func defaultRoleConfig() roleConfig {
	return roleConfig{
		minConnectGap: 30 * time.Second,
		jitter: func() time.Duration {
			n, _ := rand.Int(rand.Reader, big.NewInt(4000))
			return time.Second + time.Duration(n.Int64())*time.Millisecond
		},
	}
}

// leaderHooks are what becoming leader does besides serving forwarded calls.
type leaderHooks struct {
	reload   func() // re-reads the device: pairing may have finished while we were a follower
	local    func() waNet
	paired   func() bool
	connect  func() error
	register func(context.Context) func()
	stop     func()
}

// runRole makes h the leader if the store lock is free, otherwise a follower
// that keeps trying to take over. It returns when ctx is done.
func (h *Handler) runRole(ctx context.Context, p rolePaths, rc roleConfig, hooks leaderHooks) {
	if lock, err := tryLockFile(p.lock); err == nil {
		h.lead(ctx, p, rc, hooks, lock)
		return
	} else if !errors.Is(err, errLocked) {
		h.log.Warnf("leader lock: %v; serving read tools only", err)
	}
	h.setNet(&remoteNet{sock: p.sock})
	h.log.Infof("follower: another process holds the WhatsApp connection")
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(rc.jitter()):
		}
		lock, err := tryLockFile(p.lock)
		if err != nil {
			continue
		}
		h.log.Infof("follower: leader is gone, taking over")
		h.lead(ctx, p, rc, hooks, lock)
		return
	}
}

func (h *Handler) lead(ctx context.Context, p rolePaths, rc roleConfig, hooks leaderHooks, lock *os.File) {
	defer lock.Close()
	h.limiter.load(p.sends)
	hooks.reload()
	h.setNet(hooks.local())
	unregister := hooks.register(ctx)
	defer unregister()

	ln, err := listenLeader(p.sock)
	if err != nil {
		h.log.Warnf("leader socket: %v; other processes will serve read tools only", err)
	} else {
		defer os.Remove(p.sock)
		defer ln.Close()
		srv := &rpcServer{h: h, seen: map[string]*rpcEntry{}}
		go srv.serve(ln)
	}

	if hooks.paired() {
		if wait := rc.minConnectGap - time.Since(readLastConnect(lock)); wait > 0 {
			h.log.Infof("leader: waiting %s before connecting", wait.Round(time.Second))
			select {
			case <-ctx.Done():
				return
			case <-time.After(wait):
			}
		}
		writeLastConnect(lock, time.Now())
		if err := hooks.connect(); err != nil {
			h.log.Warnf("leader: failed to connect to WhatsApp: %v", err)
		} else {
			h.log.Infof("leader: connected")
		}
	} else {
		h.log.Infof("leader: not paired yet; run `mcp-whatsapp pair`")
	}
	<-ctx.Done()
	hooks.stop()
}

func readLastConnect(lock *os.File) time.Time {
	buf := make([]byte, 32)
	n, _ := lock.ReadAt(buf, 0)
	ns, err := strconv.ParseInt(strings.TrimSpace(string(buf[:n])), 10, 64)
	if err != nil {
		return time.Time{}
	}
	return time.Unix(0, ns)
}

func writeLastConnect(lock *os.File, t time.Time) {
	_ = lock.Truncate(0)
	_, _ = lock.WriteAt([]byte(strconv.FormatInt(t.UnixNano(), 10)), 0)
}

func listenLeader(sock string) (net.Listener, error) {
	if len(sock) > 100 {
		return nil, fmt.Errorf("socket path too long (%d bytes)", len(sock))
	}
	_ = os.Remove(sock) // stale socket of a dead leader; we hold the lock
	ln, err := net.Listen("unix", sock)
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(sock, 0600); err != nil {
		ln.Close()
		return nil, err
	}
	return ln, nil
}

func (h *Handler) setNet(n waNet) {
	h.netMu.Lock()
	h.netConn = n
	h.netMu.Unlock()
}

func (h *Handler) net() waNet {
	h.netMu.RLock()
	defer h.netMu.RUnlock()
	if h.netConn == nil {
		return offlineNet{}
	}
	return h.netConn
}

// offlineNet answers before a role is chosen.
type offlineNet struct{}

func (offlineNet) IsConnected() bool { return false }
func (offlineNet) SendMessage(context.Context, types.JID, *waE2E.Message, ...whatsmeow.SendRequestExtra) (whatsmeow.SendResponse, error) {
	return whatsmeow.SendResponse{}, errNoLeader
}
func (offlineNet) Upload(context.Context, []byte, whatsmeow.MediaType) (whatsmeow.UploadResponse, error) {
	return whatsmeow.UploadResponse{}, errNoLeader
}
func (offlineNet) Download(context.Context, whatsmeow.DownloadableMessage) ([]byte, error) {
	return nil, errNoLeader
}
func (offlineNet) MarkRead(context.Context, []types.MessageID, time.Time, types.JID, types.JID, ...types.ReceiptType) error {
	return errNoLeader
}
func (offlineNet) GetGroupInfo(context.Context, types.JID) (*types.GroupInfo, error) {
	return nil, errNoLeader
}

// --- wire format ---

type rpcRequest struct {
	Advanced  *advancedRequest  `json:"advanced,omitempty"`
	ID        string            `json:"id"`
	Op        string            `json:"op"`
	To        types.JID         `json:"to,omitempty"`
	Message   []byte            `json:"message,omitempty"`
	Data      []byte            `json:"data,omitempty"`
	MediaType string            `json:"media_type,omitempty"`
	Download  *MediaDownloader  `json:"download,omitempty"`
	IDs       []types.MessageID `json:"ids,omitempty"`
	Time      time.Time         `json:"time,omitempty"`
	Chat      types.JID         `json:"chat,omitempty"`
	Sender    types.JID         `json:"sender,omitempty"`
}

type uploadWire struct {
	URL, DirectPath, Handle, ObjectID   string
	MediaKey, FileEncSHA256, FileSHA256 []byte
	FileLength                          uint64
}

type rpcResponse struct {
	Advanced  map[string]any          `json:"advanced,omitempty"`
	Error     string                  `json:"error,omitempty"`
	Connected bool                    `json:"connected,omitempty"`
	Send      *whatsmeow.SendResponse `json:"send,omitempty"`
	Upload    *uploadWire             `json:"upload,omitempty"`
	Data      []byte                  `json:"data,omitempty"`
	Group     *types.GroupInfo        `json:"group,omitempty"`
}

// --- leader side ---

type rpcEntry struct {
	done chan struct{}
	resp rpcResponse
	at   time.Time
}

type rpcServer struct {
	h    *Handler
	mu   sync.Mutex
	seen map[string]*rpcEntry // request ID → result, so a retried call runs once
}

const (
	maxRPCConns   = 32
	maxRPCRequest = 256 << 20 // largest media upload plus base64 overhead
)

func (s *rpcServer) serve(ln net.Listener) {
	slots := make(chan struct{}, maxRPCConns)
	for {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		select {
		case slots <- struct{}{}:
			go func() { defer func() { <-slots }(); s.handle(c) }()
		default:
			c.Close()
		}
	}
}

func (s *rpcServer) handle(c net.Conn) {
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(6 * time.Minute))
	var req rpcRequest
	if err := json.NewDecoder(io.LimitReader(c, maxRPCRequest)).Decode(&req); err != nil {
		return
	}
	resp := s.once(req)
	_ = json.NewEncoder(c).Encode(resp)
}

func (s *rpcServer) once(req rpcRequest) rpcResponse {
	if req.ID == "" || idempotentOps[req.Op] {
		return s.exec(req) // reads are safe to repeat; caching downloads would pin media in memory
	}
	s.mu.Lock()
	for id, e := range s.seen {
		if time.Since(e.at) > 10*time.Minute {
			delete(s.seen, id)
		}
	}
	if e, ok := s.seen[req.ID]; ok {
		s.mu.Unlock()
		<-e.done
		return e.resp
	}
	e := &rpcEntry{done: make(chan struct{}), at: time.Now()}
	s.seen[req.ID] = e
	s.mu.Unlock()
	e.resp = s.exec(req)
	close(e.done)
	return e.resp
}

// exec applies the leader's own config before touching WhatsApp, so a
// forwarded call must pass both the follower's and the leader's rules.
func (s *rpcServer) exec(req rpcRequest) rpcResponse {
	h := s.h
	n := h.net()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	fail := func(err error) rpcResponse { return rpcResponse{Error: err.Error()} }

	switch req.Op {
	case "advanced":
		if req.Advanced == nil {
			return fail(fmt.Errorf("missing advanced request"))
		}
		result, err := h.executeAdvanced(ctx, *req.Advanced)
		if err != nil {
			return fail(err)
		}
		return rpcResponse{Advanced: result}
	case "connected":
		return rpcResponse{Connected: n.IsConnected()}
	case "send":
		msg := &waE2E.Message{}
		if err := proto.Unmarshal(req.Message, msg); err != nil {
			return fail(err)
		}
		if msg.GetReactionMessage() != nil && !h.cfg.chatAllowed(req.To.String()) {
			return rpcResponse{Error: "leader: chat not allowed by MCP_WHATSAPP_CHAT_ALLOWLIST"}
		}
		if guard := h.guarded(req.To.User); guard != "" { // claims a budget slot, so it runs last
			return rpcResponse{Error: "leader: " + guard}
		}
		r, err := n.SendMessage(ctx, req.To, msg)
		if err != nil {
			return fail(err)
		}
		return rpcResponse{Send: &r}
	case "upload":
		switch {
		case h.cfg.ReadOnly:
			return rpcResponse{Error: "leader: server is in read-only mode"}
		case req.To.User == "":
			return rpcResponse{Error: "upload: missing recipient"}
		case !h.cfg.allowed(req.To.User):
			return rpcResponse{Error: "leader: recipient not allowed by MCP_WHATSAPP_ALLOWLIST"}
		case !h.limiter.available(h.cfg.MaxSendsPerMinute):
			return rpcResponse{Error: "leader: send rate limit reached"}
		}
		r, err := n.Upload(ctx, req.Data, whatsmeow.MediaType(req.MediaType))
		if err != nil {
			return fail(err)
		}
		return rpcResponse{Upload: &uploadWire{r.URL, r.DirectPath, r.Handle, r.ObjectID, r.MediaKey, r.FileEncSHA256, r.FileSHA256, r.FileLength}}
	case "download":
		if req.Download == nil || req.Download.ChatJID == "" || req.Download.MsgID == "" {
			return rpcResponse{Error: "download: missing chat or message ID"}
		}
		if !h.cfg.chatAllowed(req.Download.ChatJID) {
			return rpcResponse{Error: "leader: chat not allowed by MCP_WHATSAPP_CHAT_ALLOWLIST"}
		}
		msg, err := h.store.GetMediaInfo(ctx, req.Download.ChatJID, req.Download.MsgID)
		if err != nil || msg == nil {
			return rpcResponse{Error: "download: message not found in the leader's store"}
		}
		d, err := buildDownloader(msg)
		if err != nil {
			return fail(err)
		}
		data, err := n.Download(ctx, d)
		if err != nil {
			return fail(err)
		}
		return rpcResponse{Data: data}
	case "markread":
		if len(req.IDs) == 0 || len(req.IDs) > 50 {
			return rpcResponse{Error: "markread: 1 to 50 message IDs"}
		}
		if !h.cfg.chatAllowed(req.Chat.String()) {
			return rpcResponse{Error: "leader: chat not allowed by MCP_WHATSAPP_CHAT_ALLOWLIST"}
		}
		return fail2(n.MarkRead(ctx, req.IDs, req.Time, req.Chat, req.Sender))
	case "groupinfo":
		if !h.cfg.chatAllowed(req.To.String()) {
			return rpcResponse{Error: "leader: chat not allowed by MCP_WHATSAPP_CHAT_ALLOWLIST"}
		}
		g, err := n.GetGroupInfo(ctx, req.To)
		if err != nil {
			return fail(err)
		}
		return rpcResponse{Group: g}
	}
	return rpcResponse{Error: "unknown op " + req.Op}
}

func fail2(err error) rpcResponse {
	if err != nil {
		return rpcResponse{Error: err.Error()}
	}
	return rpcResponse{}
}

// --- follower side ---

type remoteNet struct{ sock string }

func newRequestID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// idempotentOps may be retried even if a leader died mid-request; anything
// that acts on WhatsApp is not, since a new leader cannot know it already ran.
var idempotentOps = map[string]bool{"connected": true, "groupinfo": true, "download": true}

// call sends one request. Retries reuse the ID, which the leader deduplicates.
func (r *remoteNet) call(ctx context.Context, req rpcRequest, timeout time.Duration) (rpcResponse, error) {
	if req.ID == "" {
		req.ID = newRequestID()
	}
	attempts := 1
	if idempotentOps[req.Op] {
		attempts = 2
	}
	var lastErr error
	for attempt := 0; attempt < attempts; attempt++ {
		resp, sent, err := r.roundTrip(ctx, req, timeout)
		if err == nil {
			if resp.Error != "" {
				return resp, errors.New(resp.Error)
			}
			return resp, nil
		}
		if !sent {
			return rpcResponse{}, errNoLeader
		}
		lastErr = err
		time.Sleep(300 * time.Millisecond)
	}
	if !idempotentOps[req.Op] {
		return rpcResponse{}, fmt.Errorf("leader stopped answering mid-request; the %s may or may not have happened, check before retrying", req.Op)
	}
	return rpcResponse{}, fmt.Errorf("leader did not answer: %v", lastErr)
}

func (r *remoteNet) roundTrip(ctx context.Context, req rpcRequest, timeout time.Duration) (rpcResponse, bool, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var d net.Dialer
	c, err := d.DialContext(ctx, "unix", r.sock)
	if err != nil {
		return rpcResponse{}, false, err
	}
	defer c.Close()
	stop := context.AfterFunc(ctx, func() { c.Close() })
	defer stop()
	if dl, ok := ctx.Deadline(); ok {
		_ = c.SetDeadline(dl)
	}
	if err := json.NewEncoder(c).Encode(req); err != nil {
		return rpcResponse{}, true, err
	}
	var resp rpcResponse
	if err := json.NewDecoder(bufio.NewReader(c)).Decode(&resp); err != nil {
		return rpcResponse{}, true, err
	}
	return resp, true, nil
}

func (r *remoteNet) IsConnected() bool {
	resp, err := r.call(context.Background(), rpcRequest{Op: "connected"}, 2*time.Second)
	return err == nil && resp.Connected
}

func (r *remoteNet) SendMessage(ctx context.Context, to types.JID, message *waE2E.Message, _ ...whatsmeow.SendRequestExtra) (whatsmeow.SendResponse, error) {
	raw, err := proto.Marshal(message)
	if err != nil {
		return whatsmeow.SendResponse{}, err
	}
	resp, err := r.call(ctx, rpcRequest{Op: "send", To: to, Message: raw}, time.Minute)
	if err != nil || resp.Send == nil {
		return whatsmeow.SendResponse{}, orMissing(err, "send")
	}
	return *resp.Send, nil
}

func (r *remoteNet) Upload(ctx context.Context, plaintext []byte, appInfo whatsmeow.MediaType) (whatsmeow.UploadResponse, error) {
	to, _ := ctx.Value(recipientKey{}).(types.JID)
	resp, err := r.call(ctx, rpcRequest{Op: "upload", To: to, Data: plaintext, MediaType: string(appInfo)}, 5*time.Minute)
	if err != nil || resp.Upload == nil {
		return whatsmeow.UploadResponse{}, orMissing(err, "upload")
	}
	u := resp.Upload
	return whatsmeow.UploadResponse{URL: u.URL, DirectPath: u.DirectPath, Handle: u.Handle, ObjectID: u.ObjectID,
		MediaKey: u.MediaKey, FileEncSHA256: u.FileEncSHA256, FileSHA256: u.FileSHA256, FileLength: u.FileLength}, nil
}

func (r *remoteNet) Download(ctx context.Context, msg whatsmeow.DownloadableMessage) ([]byte, error) {
	md, ok := msg.(*MediaDownloader)
	if !ok {
		return nil, fmt.Errorf("download: unsupported media type %T", msg)
	}
	resp, err := r.call(ctx, rpcRequest{Op: "download", Download: md}, 5*time.Minute)
	if err != nil {
		return nil, err
	}
	return resp.Data, nil
}

func (r *remoteNet) MarkRead(ctx context.Context, ids []types.MessageID, timestamp time.Time, chat, sender types.JID, _ ...types.ReceiptType) error {
	_, err := r.call(ctx, rpcRequest{Op: "markread", IDs: ids, Time: timestamp, Chat: chat, Sender: sender}, time.Minute)
	return err
}

func (r *remoteNet) GetGroupInfo(ctx context.Context, jid types.JID) (*types.GroupInfo, error) {
	resp, err := r.call(ctx, rpcRequest{Op: "groupinfo", To: jid}, time.Minute)
	if err != nil || resp.Group == nil {
		return nil, orMissing(err, "group info")
	}
	return resp.Group, nil
}

func orMissing(err error, what string) error {
	if err != nil {
		return err
	}
	return fmt.Errorf("leader returned no %s", what)
}

type recipientKey struct{}

// withRecipient tells a forwarded upload where the media will be sent, so the
// leader can refuse before anything leaves the machine.
func withRecipient(ctx context.Context, to types.JID) context.Context {
	return context.WithValue(ctx, recipientKey{}, to)
}

// --- send budget ---

// sendLimiter is the rolling-minute send budget. The leader persists it so a
// takeover does not grant a fresh budget inside the same minute.
type sendLimiter struct {
	mu    sync.Mutex
	times []time.Time
	path  string
}

func (l *sendLimiter) load(path string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.path = path
	l.times = nil // the persisted window already holds this process's forwarded sends
	data, err := os.ReadFile(path)
	if err != nil {
		return
	}
	var ns []int64
	if json.Unmarshal(data, &ns) == nil {
		for _, n := range ns {
			l.times = append(l.times, time.Unix(0, n))
		}
	}
}

// available reports whether a slot is free without taking it.
func (l *sendLimiter) available(limit int) bool {
	if limit < 0 {
		return true
	}
	if limit == 0 {
		limit = 20
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	n := 0
	for _, t := range l.times {
		if time.Since(t) < time.Minute {
			n++
		}
	}
	return n < limit
}

func (l *sendLimiter) claim(limit int) bool {
	if limit < 0 {
		return true
	}
	if limit == 0 {
		limit = 20
	}
	now := time.Now()
	l.mu.Lock()
	defer l.mu.Unlock()
	kept := l.times[:0]
	for _, t := range l.times {
		if now.Sub(t) < time.Minute {
			kept = append(kept, t)
		}
	}
	l.times = kept
	if len(l.times) >= limit {
		return false
	}
	l.times = append(l.times, now)
	if err := l.save(); err != nil {
		l.times = l.times[:len(l.times)-1]
		return false
	}
	return true
}

// save fails closed: an unrecorded send would let the next leader reuse it.
func (l *sendLimiter) save() error {
	if l.path == "" {
		return nil
	}
	ns := make([]int64, len(l.times))
	for i, t := range l.times {
		ns[i] = t.UnixNano()
	}
	data, _ := json.Marshal(ns)
	tmp := l.path + ".tmp"
	if err := os.WriteFile(tmp, data, 0600); err != nil {
		return err
	}
	return os.Rename(tmp, l.path)
}
