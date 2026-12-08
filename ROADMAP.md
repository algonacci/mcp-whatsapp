# ROADMAP

Status vs the upstream feature backlog ([lharries/whatsapp-mcp](https://github.com/lharries/whatsapp-mcp)) issues & PRs, and what is left to build. Everything here respects the two hard constraints of this project:

1. **No HTTP server** — single binary over MCP stdio only (no attack surface, no token auth to maintain).
2. **Anti-ban first** — read tools never touch WhatsApp servers; send-side actions are rate-limited, audited and allowlistable.

## Shipped

Correctness/security/infra from upstream (all resolved by architecture or fixes): client-outdated 405 (whatsmeow tracked at latest), media 403 (`direct_path` capture), REST API path traversal & 0.0.0.0 exposure (no REST API exists), LID normalization, rowid last-message JOIN, FTS5 + indexes + WAL, stderr-only logging, dropped message types (reactions/polls/edits/captions/outgoing/forwarded/DeviceSent), `.bin` documents, media filename collisions, timestamp serialization, store permissions, read-only mode, recipient allowlist, phone pairing, transcription, edit/delete, pure-Go SQLite.

Features already built: `sender_name` resolution, `get_group_info`, `mark_read`, `screenshot` (chat list + thread PNG), reply quoting + mentions, `react_message`, send rate limit + audit log, webhook POST, read-side chat allowlist, auto-download media.
Post-fork additions (Dec 2026): offline digest server (`mcp-whatsapp digest --chat`) — a second read-only MCP surface over SQLite (`PRAGMA query_only=1`), scoped to one chat at startup, no WhatsApp connection, no write tools (least-privilege surface for summarization jobs, part of #14); `MCP_WHATSAPP_QUIET` log suppression; QR refresh counter + `MCP_WHATSAPP_DEBUG` protocol logging; NULL-safe message row scans.

Optional auto-transcription of incoming voice notes (#4) uses Groq `whisper-large-v3` when a transcription key is set. Results are available as `transcript` in `list_messages` and `get_message_context`.

- **#2 Release packaging.** Local GoReleaser builds CGO-free archives for Linux, macOS, and Windows on amd64 and arm64, with SHA-256 checksums. [PR #13](https://github.com/algonacci/mcp-whatsapp/pull/13)
- **#3 Contact sync.** On connect, the server imports names from the local WhatsApp contact store and resolves known LID aliases to phone-number JIDs. [PR #11](https://github.com/algonacci/mcp-whatsapp/pull/11)
- **#5 JSON history export.** `export_history` writes one chat or all visible chats to JSON under `<store>/exports`. [PR #12](https://github.com/algonacci/mcp-whatsapp/pull/12)
- **#6 Webhook signing.** `MCP_WHATSAPP_WEBHOOK_SECRET` signs the raw JSON body with HMAC-SHA256. [PR #9](https://github.com/algonacci/mcp-whatsapp/pull/9)
- **#7 Quoted media replies.** `send_file` and `send_audio_message` accept `reply_to` for a message in the destination chat. [PR #10](https://github.com/algonacci/mcp-whatsapp/pull/10)

## Now — low risk, small

No open items.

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
| 18 | Windows native validation with a live WhatsApp session | #341 | CGO-free build already compiles |
| 19 | Status/newsletter read support | #310 | filtered today by design; would need an opt-in flag |

## Won't build

- REST bridge (upstream's `:8080` API) — the entire class of #215/#241/#387/#394 security issues disappears with it.
- Node/wppconnect/Baileys sidecar bridge (#298) — different stack, same job.
- WhatsApp Cloud API (#69) — business API, cannot read personal chats.

## Maintenance chores (recurring)

- Track whatsmeow releases; bump on any `client outdated (405)` regression (`go get go.mau.fi/whatsmeow@latest`).
- Re-pair every ~20 days of inactivity (WhatsApp device lifetime).
