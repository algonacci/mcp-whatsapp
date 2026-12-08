# Auto-transcribe voice note WhatsApp masuk

Status disetujui untuk implementasi.

## Tujuan

Voice note WhatsApp yang baru masuk ditranskrip otomatis di latar belakang ketika `MCP_WHATSAPP_TRANSCRIBE_KEY` terisi. Dengan key saja, server memakai Groq dan `whisper-large-v3`. Tanpa key, server MCP tetap bisa mulai dan berjalan seperti biasa, dengan auto-transcribe nonaktif.

## Aktor dan alur

1. Operator mengisi `MCP_WHATSAPP_TRANSCRIBE_KEY` pada proses yang bisa menjadi leader. Server memakai konfigurasi dan klien STT yang sama dengan tool `transcribe_audio`. Jika URL kosong dan key terisi, URL efektifnya `https://api.groq.com/openai/v1/audio/transcriptions`. Model bawaan tetap `whisper-large-v3`. Nilai eksplisit `MCP_WHATSAPP_TRANSCRIBE_URL` dan `MCP_WHATSAPP_TRANSCRIBE_MODEL` berlaku untuk kedua jalur. [Dokumentasi Groq](https://console.groq.com/docs/speech-to-text)
2. Leader menyimpan pesan WhatsApp baru terlebih dulu. Untuk voice note masuk (`AudioMessage.PTT=true`) dari chat yang lolos `MCP_WHATSAPP_CHAT_ALLOWLIST`, leader menjadwalkan pekerjaan STT di latar belakang. Allowlist kosong mencakup chat pribadi dan grup. `MCP_WHATSAPP_AUTO_MEDIA` tetap mengatur unduhan media umum. Key STT yang terisi sudah cukup untuk mengunduh voice note yang perlu ditranskrip.
3. Pekerjaan memakai file media lokal jika sudah tersedia, atau mengambilnya lewat jalur unduh yang ada. Endpoint STT menerima file audio dan parameter transkripsi. Server menyimpan hasil di SQLite untuk pesan yang sama dan menyajikannya sebagai `transcript` di `list_messages` dan `get_message_context` pada server MCP utama. `content` dan caption asli tetap utuh.
4. Jika antrean penuh, unduhan gagal, atau STT gagal, voice note tetap tersedia dan server terus memproses pesan lain. Selama endpoint manual terkonfigurasi, operator tetap bisa memanggil `transcribe_audio` untuk pesan itu.

## Contoh konkret

| Situasi | Hasil yang diharapkan |
|---|---|
| Key dan URL kosong | MCP mulai normal. Pesan disimpan seperti biasa dan auto-transcribe mengirim nol permintaan. |
| URL kompatibel OpenAI eksplisit tanpa key | Auto-transcribe nonaktif. Pemanggilan manual ke endpoint tanpa autentikasi tetap didukung. |
| Key terisi, URL dan model kosong, `MCP_WHATSAPP_AUTO_MEDIA` mati | Voice note masuk yang diizinkan diproses dengan Groq `whisper-large-v3`. |
| Audio biasa, voice note kiriman sendiri, pesan dari history sync, atau chat di luar allowlist | Pesan mengikuti alur yang sudah berlaku. Auto-transcribe mengirim nol permintaan untuk pesan tersebut. |
| Groq mengembalikan 401 atau 429, timeout, atau teks kosong | Pesan aslinya tetap tersedia, `transcript` absen, dan MCP tetap melayani tool serta menerima pesan. |
| Event yang sama diterima dua kali saat pekerjaan aktif atau setelah hasilnya tersimpan | Hanya satu permintaan STT otomatis untuk pekerjaan tersebut. |

## Di luar scope

- Backfill riwayat, layanan antrean persisten, retry otomatis, dan pemrosesan ulang massal.
- Pencarian isi transkrip via FTS dan transkrip di digest offline, snapshot, atau webhook.
- Tool, flag, dan variabel lingkungan baru, serta workflow GitHub Actions.

## Aturan

Lihat [invariants.md](invariants.md) untuk `STT-001` sampai `STT-010`.
