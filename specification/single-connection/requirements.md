# Satu koneksi WhatsApp per store (leader/follower)

## Tujuan

Semua klien AI di satu mesin (Claude Code, Codex, opencode, Antigravity, ...)
boleh menyalakan `mcp-whatsapp` masing-masing, tapi hanya **satu** proses per
store yang konek ke WhatsApp. Proses lain tetap memberi tool yang sama ke
kliennya, tanpa membuka koneksi sendiri. Tujuannya anti-ban: tidak ada lagi
koneksi baru yang saling menggantikan ("stream replaced") tiap kali klien
dibuka, dan batas kirim per menit berlaku untuk akun, bukan per proses.

## Masalah sekarang (bukti, 7 Des 2026)

- Enam proses `mcp-whatsapp` jalan bersamaan dari lima klien berbeda. Hanya
  yang paling baru punya koneksi TCP ke server WhatsApp; sisanya sudah
  ditendang dan diam.
- Setiap proses baru memanggil `client.Connect()` dan menggantikan koneksi
  yang lama. Proses lama tidak tahu, jadi tool kirimnya gagal.
- `MCP_WHATSAPP_MAX_SENDS_PER_MINUTE` dihitung per proses
  (`Handler.sendTimes`). Dengan N proses, batas efektifnya N × 20.

## Di luar scope

- Daemon terpisah / service systemd / auto-start. Leader tetap salah satu
  proses yang dinyalakan klien MCP.
- API HTTP/TCP atau akses dari mesin lain. Komunikasi hanya lokal.
- Banyak akun atau banyak device dalam satu store.
- Mengubah daftar tool, nama, atau argumennya.
- Server `digest` (sudah offline, tidak terpengaruh).
- Mengubah format database atau skema tabel.
- Menghentikan atau membersihkan proses lama yang sedang jalan.

## Aktor dan alur

- **Leader**: proses yang memegang lock store. Satu-satunya yang konek ke
  WhatsApp, menerima event, menulis pesan masuk ke DB, menjalankan webhook,
  auto-media, dan pembatas kirim.
- **Follower**: proses lain di store yang sama. Tidak pernah konek. Tool baca
  dijawab dari DB bersama. Tool yang butuh koneksi diteruskan ke leader lewat
  socket lokal.

Alur:

1. Proses mulai, membuka DB, lalu mencoba mengambil lock `store/leader.lock`
   tanpa menunggu.
2. Dapat lock → jadi leader: buka socket lokal, lalu `Connect()`.
3. Tidak dapat lock → jadi follower: tidak memanggil `Connect()`, melayani
   tool lewat DB dan socket leader.
4. Leader berhenti (klien ditutup, crash) → lock lepas otomatis. Follower
   mencoba mengambil alih dengan jeda acak; tepat satu yang menang dan konek.
5. Tool yang butuh koneksi saat belum ada leader → gagal dengan pesan jelas,
   tidak menunggu tanpa batas.

## Contoh konkret

| Situasi | Hasil yang diharapkan |
|---|---|
| Klien pertama dibuka | Prosesnya jadi leader dan konek. Log: `leader: connected` |
| Klien kedua dibuka saat leader hidup | Jadi follower, **tidak** ada koneksi baru ke WhatsApp, leader tetap konek |
| Follower memanggil `list_chats` | Jawaban dari DB, sama dengan di leader |
| Follower memanggil `send_message` | Diteruskan ke leader, terkirim sekali, `[audit]` tercatat di log leader |
| 3 proses masing-masing kirim 15 pesan dalam semenit, limit 20 | Total terkirim 20, sisanya ditolak dengan pesan rate limit |
| Leader ditutup, 2 follower hidup | Dalam ≤ 10 detik tepat satu follower jadi leader dan konek; yang lain tetap follower |
| Semua leader mati dan takeover gagal konek (mis. offline) | Follower tetap melayani tool baca; tool kirim gagal dengan `no WhatsApp connection available` |
| `mcp-whatsapp pair` saat ada leader | Ditolak: `a running server holds the session; close it before pairing` |
| Proses dikill -9 | Lock dilepas OS; tidak ada file lock basi yang memblokir proses berikutnya |
| User lain di mesin yang sama mencoba konek ke socket | Ditolak oleh permission file (0600, dir 0700) |

## Aturan

Semua aturan di [invariants.md](invariants.md): `WA-SINGLE-001` sampai
`WA-SINGLE-011`.

## Keputusan (dikonfirmasi owner)

1. Follower boleh kirim: aksi diteruskan ke leader lewat unix socket di store
   dir, dan limit dihitung di leader.
2. Config follower **dan** leader dua-duanya dicek. Yang paling ketat menang.
3. Takeover otomatis dengan jeda acak 1-5 detik, paling banyak satu
   `Connect()` per 30 detik per store.
4. Windows: lock pakai `LockFileEx`, socket pakai AF_UNIX. Kalau socket gagal,
   follower hanya melayani tool baca.
5. `screenshot` dan `transcribe_audio` di follower tidak punya jalur sendiri.
   Setiap panggilan jaringannya (status koneksi, download media) lewat leader.
