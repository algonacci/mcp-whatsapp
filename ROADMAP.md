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
- **#8 Scoped history backfill.** `backfill_history` requests a bounded batch for one explicitly allowed chat. The leader checks the request identifier before downloading a response and imports only matching history. [PR #18](https://github.com/algonacci/mcp-whatsapp/pull/18)
- **#9 Polls.** `send_poll` uses the advanced-mode allowlists and send quota. `get_poll_tally` reads locally observed aggregate votes, including changes and withdrawals. [PR #19](https://github.com/algonacci/mcp-whatsapp/pull/19)
- **#10 Group management.** `get_group_info` reads the local cache and `refresh_group_info` explicitly refreshes it. Group mutations require operator confirmation and the leader's admin rate limit. [PR #20](https://github.com/algonacci/mcp-whatsapp/pull/20)
- **#11 Contact blocking and local chat deletion.** `block_contact` requires approval for the exact contact. `delete_local_chat` removes local history and cached media from the selected profile and guards against replaying purged history. [PR #21](https://github.com/algonacci/mcp-whatsapp/pull/21)
- **#12 Multi-account profiles.** `--profile` isolates the session, database, media, exports, and leader lock for serve, pair, and digest. [PR #15](https://github.com/algonacci/mcp-whatsapp/pull/15)
- **#13 Local MCPB bundles.** GoReleaser packages the stdio binary for Linux, macOS, and Windows on amd64 and arm64. [PR #16](https://github.com/algonacci/mcp-whatsapp/pull/16)
- **#14 Untrusted output.** The MCP server and digest label data originating from WhatsApp, identify attachments, and bound text and response size while retaining valid JSON. [PR #14](https://github.com/algonacci/mcp-whatsapp/pull/14)
- **#15 Unread and mentions.** Locally observed incoming messages and the linked account's own read activity drive screenshot badges without sending a receipt when rendered. [PR #17](https://github.com/algonacci/mcp-whatsapp/pull/17)

## Now — low risk, small

No open items.

## Next — medium effort, low-to-moderate risk

No open items.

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
