package main

import (
	"context"
	"database/sql"
	"errors"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/mdp/qrterminal/v3"
	mcp "github.com/modelcontextprotocol/go-sdk/mcp"
	"go.mau.fi/whatsmeow"
	waStore "go.mau.fi/whatsmeow/store"
	"go.mau.fi/whatsmeow/store/sqlstore"
	"go.mau.fi/whatsmeow/types"
)

var version = "0.1.0"

func newServingClient(device *waStore.Device, debug bool) *whatsmeow.Client {
	client := whatsmeow.NewClient(device, newStderrLogger("whatsmeow", debug))
	client.ManualHistorySyncDownload = true
	client.DisableManualHistorySyncReceipt = true
	return client
}

func main() {
	tightenUmask()
	logf := log.New(os.Stderr, "mcp-whatsapp ", 0)
	cfg, args, err := selectProfile(LoadConfig(), os.Args[1:])
	if err != nil {
		logf.Fatal(err)
	}
	if len(args) > 0 {
		switch args[0] {
		case "pair":
			pairFlags := flag.NewFlagSet("pair", flag.ExitOnError)
			phone := pairFlags.String("phone", "", "pair by phone number instead of QR code")
			pairFlags.Parse(args[1:])
			if err := runPair(cfg, logf, *phone); err != nil {
				logf.Fatalf("pairing failed: %v", err)
			}
			return
		case "digest":
			// Offline, read-only MCP surface over the message store, scoped to
			// one chat. No WhatsApp connection is ever opened.
			digestFlags := flag.NewFlagSet("digest", flag.ExitOnError)
			chat := digestFlags.String("chat", "", "chat to scope reads to (phone number or chat JID, e.g. a …@g.us group)")
			digestFlags.Parse(args[1:])
			if err := runDigest(cfg, *chat, logf); err != nil {
				logf.Fatalf("digest MCP stopped: %v", err)
			}
			return
		default:
			// A typo must not open a second live WhatsApp connection with write tools.
			logf.Fatalf("unknown command %q (use: pair, digest, or no argument to serve)", args[0])
		}
	}
	runServe(cfg, logf)
}

// runServe runs the MCP stdio server; when a WhatsApp session exists the
// client also connects in the background so messages keep syncing.
func runServe(cfg Config, logf *log.Logger) {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	store, err := OpenStore(cfg.StoreDir)
	if err != nil {
		logf.Fatalf("failed to open store: %v", err)
	}
	defer store.Close()

	container, err := sessionContainer(ctx, cfg, logf)
	if err != nil {
		logf.Fatalf("failed to open session store: %v", err)
	}
	device, err := container.GetFirstDevice(ctx)
	if err != nil {
		if !errors.Is(err, sql.ErrNoRows) {
			logf.Fatalf("failed to load device: %v", err)
		}
		device = container.NewDevice()
	}

	client := newServingClient(device, cfg.Debug)
	handler := &Handler{client: client, store: store, cfg: cfg, log: newStderrLogger("handler", false)}

	server := mcp.NewServer(&mcp.Implementation{Name: "mcp-whatsapp", Version: version}, nil)
	handler.RegisterTools(server)

	roleCtx, stopRole := context.WithCancel(ctx)
	roleDone := make(chan struct{})
	go func() {
		defer close(roleDone)
		handler.runRole(roleCtx, storeRolePaths(cfg.StoreDir), defaultRoleConfig(), leaderHooks{
			reload: func() {
				d, err := container.GetFirstDevice(ctx)
				if err == nil && d == nil {
					err = sql.ErrNoRows
				}
				if err != nil {
					if errors.Is(err, sql.ErrNoRows) && client.Store.ID != nil {
						client = newServingClient(container.NewDevice(), cfg.Debug)
						handler.setClient(client)
					}
					return
				}
				if sameDevice(d.ID, client.Store.ID) {
					return
				}
				client = newServingClient(d, cfg.Debug)
				handler.setClient(client)
			},
			local:    func() waNet { return client },
			paired:   func() bool { return client.Store.ID != nil },
			connect:  func() error { return client.Connect() },
			register: handler.Register,
			stop:     func() { client.Disconnect() },
		})
	}()

	if err := server.Run(ctx, &mcp.StdioTransport{}); err != nil {
		logf.Printf("MCP server stopped: %v", err)
	}
	stopRole()
	<-roleDone
}

// runPair links a WhatsApp device via QR code or phone-number pairing code,
// then exits; the MCP server is run normally afterwards.
func runPair(cfg Config, logf *log.Logger, phone string) error {
	if err := mkdirPrivate(cfg.StoreDir); err != nil {
		return err
	}
	lock, err := tryLockFile(storeRolePaths(cfg.StoreDir).lock)
	if errors.Is(err, errLocked) {
		return fmt.Errorf("a running server holds the session; close it before pairing")
	} else if err != nil {
		return err
	}
	defer lock.Close()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	container, err := sessionContainer(ctx, cfg, logf)
	if err != nil {
		return fmt.Errorf("failed to open session store: %v", err)
	}
	device, err := container.GetFirstDevice(ctx)
	if err != nil {
		if !errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("failed to load device: %v", err)
		}
		device = container.NewDevice()
	}

	// whatsmeow logs the raw QR payload (device secret) at debug level.
	client := whatsmeow.NewClient(device, newStderrLogger("whatsmeow", false))
	if client.Store.ID != nil {
		logf.Printf("already paired as %s; nothing to do", client.Store.ID.User)
		return nil
	}

	qrChan, err := client.GetQRChannel(ctx)
	if err != nil {
		return fmt.Errorf("failed to prepare QR channel: %v", err)
	}
	if wait := 30*time.Second - time.Since(readLastConnect(lock)); wait > 0 {
		return fmt.Errorf("a WhatsApp connection was opened moments ago; retry in %s", wait.Round(time.Second))
	}
	writeLastConnect(lock, time.Now())
	if err := client.Connect(); err != nil {
		return fmt.Errorf("failed to connect: %v", err)
	}
	defer client.Disconnect()

	if phone != "" {
		phone = strings.TrimPrefix(phone, "+")
		// The pairing code is only valid while the QR login websocket is up.
		first := <-qrChan
		if first.Event != "code" {
			return fmt.Errorf("unexpected QR channel event: %s (%v)", first.Event, first.Error)
		}
		code, err := client.PairPhone(ctx, phone, true, whatsmeow.PairClientChrome, "Chrome (Linux)")
		if err != nil {
			return fmt.Errorf("failed to request pairing code: %v", err)
		}
		fmt.Fprintf(os.Stderr, "Enter this pairing code in WhatsApp on your phone:\n  Settings > Linked Devices > Link a Device > Link with phone number instead\n\n  %s\n\n(code expires quickly)\n", code)
	} else {
		fmt.Fprintln(os.Stderr, "Scan this QR code with WhatsApp: Settings > Linked Devices > Link a Device")
	}

	var qrCount int
	for evt := range qrChan {
		switch {
		case evt == whatsmeow.QRChannelSuccess:
			logf.Printf("paired successfully as %s", client.Store.ID.User)
			// The server sends a 515 reconnect directive right after pairing.
			// Exiting before that reconnect settles can leave stale session
			// keys in the store, which fail with 401 on the next start.
			deadline := time.Now().Add(45 * time.Second)
			for time.Now().Before(deadline) {
				if client.IsConnected() && client.IsLoggedIn() {
					time.Sleep(2 * time.Second) // let the store finish persisting keys
					logf.Printf("session persisted; start the MCP server normally now")
					return nil
				}
				time.Sleep(500 * time.Millisecond)
			}
			return fmt.Errorf("paired but the post-pair reconnect did not settle; run `mcp-whatsapp pair` again")
		case evt.Event == "code":
			if phone == "" {
				qrCount++
				if stderrIsTTY() {
					fmt.Fprint(os.Stderr, "\033[2J\033[H")
				}
				fmt.Fprintf(os.Stderr, "QR #%d refreshed at %s — scan the newest code (each expires in ~20s)\n", qrCount, time.Now().Format("15:04:05"))
				qrterminal.GenerateHalfBlock(evt.Code, qrterminal.L, os.Stderr)
				fmt.Fprintln(os.Stderr, "(waiting for scan…)")
			}
		case evt.Error != nil:
			return fmt.Errorf("pairing failed: %v", evt.Error)
		default:
			return fmt.Errorf("pairing ended: %s", evt.Event)
		}
	}
	return fmt.Errorf("QR channel closed before pairing completed")
}

// sameDevice compares paired device IDs; nil means not paired.
func sameDevice(a, b *types.JID) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

// stderrIsTTY reports whether stderr is an interactive terminal, so screen
// control sequences are only emitted where they make sense.
func stderrIsTTY() bool {
	fi, err := os.Stderr.Stat()
	return err == nil && fi.Mode()&os.ModeCharDevice != 0
}

// sessionContainer opens the whatsmeow session database (pure-Go SQLite, so
// the binary builds and runs without CGO everywhere).
func sessionContainer(ctx context.Context, cfg Config, logf *log.Logger) (*sqlstore.Container, error) {
	if err := mkdirPrivate(cfg.StoreDir); err != nil {
		return nil, err
	}
	dsn, err := sqliteDSN(filepath.Join(cfg.StoreDir, "session.db"), "_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)")
	if err != nil {
		return nil, err
	}
	return sqlstore.New(ctx, "sqlite", dsn, newStderrLogger("database", false))
}
