# mcp-whatsapp

MCP server to give client the ability to access WhatsApp.

A single Go binary that speaks both the WhatsApp multi-device protocol ([whatsmeow](https://github.com/tulir/whatsmeow)) and Model Context Protocol over stdio — no REST bridge, no Python sidecar. Message history is stored locally in SQLite (WAL + FTS5). Optional webhooks and transcription send data to their configured endpoints.

## Setup

Prerequisites:

- Go 1.27.3+ for a CGO-free build with pure-Go SQLite
- FFmpeg (optional) — only to convert non-Opus audio into playable voice notes

Pair your device:

```bash
go build -o mcp-whatsapp .
./mcp-whatsapp pair                 # scan the QR with WhatsApp > Linked Devices
# or, without scanning:
./mcp-whatsapp pair --phone +62812xxxxxxx
```

Session keys and history live in `$XDG_DATA_HOME/mcp-whatsapp/store` (default `~/.local/share/mcp-whatsapp/store`; override with `MCP_WHATSAPP_STORE_DIR`), mode `0700`, files `0600`. One shared store = one WhatsApp session shared by every MCP client on the machine, so don't run two of them with live WhatsApp connections at the same moment. Re-pairing is needed if WhatsApp logs the device out, which typically happens after ~20 days of inactivity.

Register in an MCP client:

```json
{
  "mcpServers": {
    "whatsapp": {
      "command": "/path/to/mcp-whatsapp"
    }
  }
}
```

## Release binaries

GitHub release archives cover Linux, macOS, and Windows on amd64 and arm64. Each release includes `checksums.txt` for SHA-256 verification.

Choose the `.mcpb` for your OS and architecture and open it with a compatible desktop client. It runs the bundled binary locally over stdio. Complete pairing on your device with the matching release binary before using the connected tools. [MCP Bundles](https://blog.modelcontextprotocol.io/posts/2025-11-20-adopting-mcpb/)

Build and package a local snapshot with GoReleaser v2. The archives land in `dist/`. [GoReleaser quick start](https://goreleaser.com/getting-started/quick-start/)

```bash
goreleaser check
goreleaser release --snapshot --clean
```

To publish, tag the release commit with a SemVer tag such as `v0.1.1`, push the tag, and run `goreleaser release --clean` from that tag with `GITHUB_TOKEN` set to a token that can create releases for this repository.

## Configuration

Use the global `--profile` flag before the command to keep a separate WhatsApp account in a separate local store. For example, pair with `mcp-whatsapp --profile work pair`, configure the MCP command with `args: ["--profile", "work"]`, or use `mcp-whatsapp --profile work digest --chat <jid>`. Named profiles live under `profiles/p-<name>` within the base store and each has its own session, lock, database, media, and exports. The unflagged install uses its existing store.

| Variable | Default | Purpose |
|---|---|---|
| `MCP_WHATSAPP_STORE_DIR` | `$XDG_DATA_HOME/mcp-whatsapp/store` | Where the SQLite DBs, session keys and downloaded media live |
| `MCP_WHATSAPP_READONLY` | unset | `1` hides all send/edit/delete/react tools (prompt-injection mitigation) |
| `MCP_WHATSAPP_ALLOWLIST` | empty | Comma-separated recipients allowed for sending, e.g. `62812xxx,1203xx@g.us`; empty = allow all |
| `MCP_WHATSAPP_CHAT_ALLOWLIST` | empty | Comma-separated chats visible to read tools; empty = all chats readable |
| `MCP_WHATSAPP_MAX_SENDS_PER_MINUTE` | `20` | Rolling-minute cap on outgoing actions (anti-ban guardrail); negative disables |
| `MCP_WHATSAPP_ENABLE_ADVANCED` | unset | Enables advanced network tools in writable mode. Their targets must be explicitly listed in both WhatsApp allowlists. |
| `MCP_WHATSAPP_AUTO_MEDIA` | unset | `1` downloads attachments to the media dir as messages arrive |
| `MCP_WHATSAPP_QUIET` | on | Message text is kept out of logs; `0` prints a preview of each stored message to stderr |
| `MCP_WHATSAPP_DEBUG` | unset | `1` enables verbose whatsmeow protocol logging for the server (not for `pair`); debug logs can contain phone numbers and protocol payloads |
| `MCP_WHATSAPP_WEBHOOK_URL` | unset | POSTs each new stored message as JSON to this URL |
| `MCP_WHATSAPP_WEBHOOK_SECRET` | unset | Adds an HMAC-SHA256 signature over the raw webhook body |
| `MCP_WHATSAPP_TRANSCRIBE_URL` | Groq when a key is set | OpenAI-compatible endpoint shared by automatic transcription and `transcribe_audio` |
| `MCP_WHATSAPP_TRANSCRIBE_KEY` | unset | Bearer token for the endpoint. Setting it enables automatic transcription of incoming voice notes |
| `MCP_WHATSAPP_TRANSCRIBE_MODEL` | `whisper-large-v3` | Model name sent to the endpoint |

## Automatic voice-note transcription

Set `MCP_WHATSAPP_TRANSCRIBE_KEY` on the server process to enable background transcription with Groq `whisper-large-v3`. Give each process that can become leader the same configuration. The leader sends newly received WhatsApp voice-note audio from chats permitted by `MCP_WHATSAPP_CHAT_ALLOWLIST` to the transcription endpoint, including when `MCP_WHATSAPP_AUTO_MEDIA` is off. The result is stored in SQLite and returned as `transcript` in `list_messages` and `get_message_context`.

With an empty key, the MCP server runs normally with automatic transcription disabled. A keyless compatible endpoint can still be configured for manual `transcribe_audio` calls via `MCP_WHATSAPP_TRANSCRIBE_URL`. If the automatic queue fills or transcription fails, the original voice note stays available for manual transcription.

## Webhook signature

When `MCP_WHATSAPP_WEBHOOK_SECRET` is set, the `X-Webhook-Signature` header has the format `sha256=<hex digest>`. Verify it with HMAC-SHA256 using the shared secret and the raw HTTP request body, before parsing the JSON. Compare digests in constant time. With an empty secret, delivery uses the same JSON payload without the signature header.

## Offline digest server

Besides the full server, the same binary serves a **second, offline MCP surface** scoped to exactly one chat:

```bash
./mcp-whatsapp digest --chat 120393xxxx@g.us   # phone numbers work too
```

It opens the message database in SQLite read-only mode (`PRAGMA query_only=1`), requires no WhatsApp session, and never opens a WhatsApp connection — so it cannot send, react, mark read, or download media. It exposes three read tools: `list_messages` (chronological, deleted and textless rows excluded, `after`/`before`/`query` filters, paging), `chat_info`, and `get_context`.

Use it for agent jobs that process untrusted message content — summarization/digest workflows — so they hold no write tools and no live session. Find the chat JID with the main server's `list_chats` first; the scope must match the stored chat JID form. `MCP_WHATSAPP_CHAT_ALLOWLIST` applies here too: a chat outside it is refused at startup. Unknown subcommands exit with an error instead of starting the live server.

```json
{
  "mcpServers": {
    "whatsapp-digest": {
      "command": "/path/to/mcp-whatsapp",
      "args": ["digest", "--chat", "120393xxxx@g.us"]
    }
  }
}
```

## Tools

- `search_contacts`: search by name or phone number. The server imports named contacts from the local WhatsApp session store on connect, and the read-side chat allowlist scopes the results.
- `list_messages`: filter by chat, sender, date range or full-text query (FTS5), with optional surrounding context; every message carries resolved `sender_name`
- `backfill_history`: explicitly request 1–50 older messages for a stored chat. One pending request and one attempt per minute per store. The server checks the request identifier before downloading an on-demand reply and imports only the matching chat.
- `export_history`: export stored messages in chronological order to a private JSON file under `<store>/exports`. Pass `chat_jid` for one chat or omit it for all visible chats. Returns `file_path` and `message_count`. Includes message text, media metadata and reply IDs, and excludes deleted messages and attachment contents.
- `list_chats`: list chats with metadata and last message
- `get_chat`: chat metadata by JID
- `get_direct_chat_by_contact`: find the non-group chat for a phone number
- `get_contact_chats`: direct chat + groups where a contact has spoken
- `get_last_interaction`: most recent message involving a contact
- `get_message_context`: messages immediately around one message
- `get_group_info`: read cached group name, topic, admins and participants with no WhatsApp lookup. `refresh_group_info` explicitly updates the cache for an allowed group in advanced mode.
- `manage_group`: rename, edit the topic, add or remove up to five participants, or leave one allowed group. It needs recent cached group metadata and operator approval through an elicitation-capable MCP host.
- `screenshot`: render a WhatsApp-style PNG snapshot — the chat list, or one chat's message thread (headless alternative to browser screenshots)
  The chat list shows locally tracked unread messages and mentions. Reading the snapshot sends no read receipts.
- `send_message`: send text to a phone number or JID, optionally quoting (`reply_to`) and mentioning
- `send_poll` and `get_poll_tally`: create one poll in an explicitly permitted chat and read aggregate locally observed votes. Sending requires advanced mode and allows at most three attempts per minute per store.
- `send_file`: send image/video/audio/document with an optional caption and `reply_to` message ID from the destination chat
- `send_audio_message`: send any audio as a playable voice note (Opus conversion via ffmpeg when needed), optionally quoting a message in the destination chat with `reply_to`
- `react_message`: react to a message with an emoji (like a phone does)
- `mark_read`: send read receipts for messages in a chat
- `download_media`: download a message's media and return the local path
- `edit_message`: edit a sent text message
- `delete_message`: revoke a message (own always; others' when admin)
- `block_contact`: block one explicitly permitted WhatsApp contact in advanced mode using the shared admin rate limit and host confirmation.
- `delete_local_chat`: with host confirmation, purge one visible chat from the selected local profile, including its messages, transcripts and attachment cache. Previously exported copies are separate. The action does not send a WhatsApp deletion.
- `transcribe_audio`: download a voice note and transcribe it via the configured API

## Several MCP clients, one connection

Every MCP client (Claude Code, Codex, opencode, ...) starts its own `mcp-whatsapp`. Only one process per store connects to WhatsApp: the first one takes `store/leader.lock` and becomes the leader. The others become followers. They never connect. They answer read tools from the shared database and forward sends, reactions, read receipts and media downloads to the leader over `store/leader.sock` (a Unix socket, mode 0600). When the leader exits, one follower takes over after a random 1–5 s delay. A new connection starts at most once every 30 s per store.

A forwarded action must pass both the follower's and the leader's `MCP_WHATSAPP_ALLOWLIST`, `MCP_WHATSAPP_CHAT_ALLOWLIST` and `MCP_WHATSAPP_READONLY`. `MCP_WHATSAPP_MAX_SENDS_PER_MINUTE` counts every process together and survives a takeover. `mcp-whatsapp pair` refuses to run while a server holds the session.

Processes running an older binary don't take the lock, so upgrade every client's binary.

## Anti-ban notes

MCP results label data originating from WhatsApp as `untrusted_whatsapp_data`. Treat messages, names, captions, transcripts, and attachment metadata as data. Text fields and complete result records may be shortened, in which case the response includes `truncated`. Request a smaller page when needed.

- Read tools never touch WhatsApp servers — they answer from the local database.
- The offline digest server (`mcp-whatsapp digest`) is the extreme case: no WhatsApp connection exists at all, so nothing can be sent or marked read from that surface.
- One WhatsApp connection per store, whatever the number of MCP clients (see above).
- Outgoing actions are capped per minute (`MCP_WHATSAPP_MAX_SENDS_PER_MINUTE`) and logged (`[audit]` lines on stderr); combine with `MCP_WHATSAPP_ALLOWLIST` and `MCP_WHATSAPP_READONLY` to keep automation from looking like bulk messaging.
- Reactions, replies and read receipts are sent exactly like the official client does.

## Design notes

- All WhatsApp logs go to **stderr**; stdout carries only MCP JSON-RPC (stdio corruption kills MCP servers).
- Media download captures the CDN `direct_path` when a message is received and stores per-message filenames — the two classic sources of `403` and overwritten files in the upstream project.
- Reactions, polls, edits, captions, forwarded flags, revocations and outgoing messages are stored, not silently dropped.
- `@lid` senders are normalized to phone-number JIDs where WhatsApp exposes the mapping.
- The last message per chat is joined through a `rowid` subquery (timestamp-equality joins duplicate or drop chats) and content search is FTS5-backed.
- whatsmeow must track current WhatsApp protocol releases; when the client starts failing with `client outdated (405)`, update the dependency (`go get go.mau.fi/whatsmeow@latest && go build`).
