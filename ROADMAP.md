# ROADMAP

Status vs the upstream feature backlog ([lharries/whatsapp-mcp](https://github.com/lharries/whatsapp-mcp)) issues & PRs, and what is left to build. Everything here respects the two hard constraints of this project:

1. **No HTTP server** — single binary over MCP stdio only (no attack surface, no token auth to maintain).
2. **Anti-ban first** — read tools never touch WhatsApp servers; send-side actions are rate-limited, audited and allowlistable.

## Shipped

Correctness/security/infra from upstream (all resolved by architecture or fixes): client-outdated 405 (whatsmeow tracked at latest), media 403 (`direct_path` capture), REST API path traversal & 0.0.0.0 exposure (no REST API exists), LID normalization, rowid last-message JOIN, FTS5 + indexes + WAL, stderr-only logging, dropped message types (reactions/polls/edits/captions/outgoing/forwarded/DeviceSent), `.bin` documents, media filename collisions, timestamp serialization, store permissions, read-only mode, recipient allowlist, phone pairing, transcription, edit/delete, pure-Go SQLite.

Features already built: `sender_name` resolution, `get_group_info`, `mark_read`, `screenshot` (chat list + thread PNG), reply quoting + mentions, `react_message`, send rate limit + audit log, webhook POST, read-side chat allowlist, auto-download media.
Post-fork additions (Dec 2026): offline digest server (`mcp-whatsapp digest --chat`) — a second read-only MCP surface over SQLite (`PRAGMA query_only=1`), scoped to one chat at startup, no WhatsApp connection, no write tools (least-privilege surface for summarization jobs, part of #14); `MCP_WHATSAPP_QUIET` log suppression; QR refresh counter + `MCP_WHATSAPP_DEBUG` protocol logging; NULL-safe message row scans.

## Now — low risk, small

| # | Item | Upstream | Notes |
|---|---|---|---|
| 1 | CI: GitHub Actions (build + vet + test, cross-OS incl. Windows/CGO-free build check) | #149 | keeps the pure-Go promise honest |
| 2 | Release automation (goreleaser → downloadable binaries per OS/arch) | — | makes "install to any agent machine" a one-liner |
| 3 | Contact store sync on connect: pull whatsmeow's contact store into the `contacts` table so `sender_name` covers chats never observed live | #198, #375 | read-only, zero risk |
| 4 | Auto-transcribe incoming voice notes when transcription is configured | #290 | extends `MCP_WHATSAPP_AUTO_MEDIA` |
| 5 | History export tool (JSON per chat / all chats, written under the private store) | #386, #385 | read-only |
| 6 | Webhook HMAC signing (`MCP_WHATSAPP_WEBHOOK_SECRET`) | #326 | stops forged webhook consumers |
| 7 | `send_file`/`send_audio_message` `reply_to` quoting | #404 | parity with `send_message` |

## Next — medium effort, low-to-moderate risk

| # | Item | Upstream | Notes |
|---|---|---|---|
| 8 | On-demand per-chat history backfill (request N older messages for one chat) | #364 | `BuildHistorySyncRequest` with the chat's last known message; rate-limit it — this one does talk to the server |
| 9 | Polls: create polls via `send_poll`; tally votes (PollUpdateMessage decryption) | #187, #317 | creation is a normal message; vote decryption is the hard part |
| 10 | Group management: rename, topic, add/remove participants, leave group | #356, #90 | admin actions — destructive, must stay behind allowlist + rate limit |
| 11 | Block contact / delete chat | #395, #73 | destructive; needs explicit tool consent design |
| 12 | Multi-account profiles (`--profile` → separate store dirs, one linked device each) | #357 | one active connection per profile |
| 13 | DXT manifest + Smithery listing for one-click installs | #87, #51 | packaging only |
| 14 | Prompt-injection hardening: fence untrusted message content in tool output, label media, stricter content truncation | #291, #409 | the lethal trifecta mitigation on the MCP side |
| 15 | Unread/mention tracking (process own-message read receipts) → real unread badges in `screenshot` | — | read-only |

## Later — opt-in or philosophy-stretching

| # | Item | Upstream | Notes |
|---|---|---|---|
| 16 | Local web UI (read/reply in browser) | #409 | contradicts "no HTTP"; only as a separate opt-in binary or localhost-only flag |
| 17 | Docker image | #296 | binary-first makes this optional |
| 18 | Windows native validation (real device run, not just CI build) | #341 | CGO-free build already compiles |
| 19 | Status/newsletter read support | #310 | filtered today by design; would need an opt-in flag |

## Won't build

- REST bridge (upstream's `:8080` API) — the entire class of #215/#241/#387/#394 security issues disappears with it.
- Node/wppconnect/Baileys sidecar bridge (#298) — different stack, same job.
- WhatsApp Cloud API (#69) — business API, cannot read personal chats.

## Maintenance chores (recurring)

- Track whatsmeow releases; bump on any `client outdated (405)` regression (`go get go.mau.fi/whatsmeow@latest`).
- Re-pair every ~20 days of inactivity (WhatsApp device lifetime).
