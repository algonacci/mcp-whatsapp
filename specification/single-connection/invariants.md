# Invariants: satu koneksi WhatsApp per store

| ID | Aturan | Cara cek |
|---|---|---|
| WA-SINGLE-001 | Di satu store dir, paling banyak satu proses memegang koneksi WhatsApp pada satu waktu. | Integration test: N proses dengan klien WhatsApp palsu, hitung `Connect()` aktif = ≤ 1 sepanjang tes |
| WA-SINGLE-002 | Proses yang tidak memegang `leader.lock` tidak pernah memanggil method jaringan whatsmeow (`Connect`, `SendMessage`, `Upload`, `Download`, `MarkRead`, `GetGroupInfo`). | Unit test dengan interface klien palsu yang gagal saat dipanggil di follower; lint AST: method itu hanya dipanggil lewat jalur leader |
| WA-SINGLE-003 | Lock diambil sebelum `Connect()`, dan dilepas otomatis saat proses mati (termasuk kill -9); tidak ada lock basi. | Test: proses anak ambil lock lalu di-SIGKILL, proses berikut langsung dapat lock |
| WA-SINGLE-004 | Batas `MAX_SENDS_PER_MINUTE` berlaku untuk total aksi keluar semua proses di store, bukan per proses. | Integration test: 3 follower + leader kirim 3× limit dalam semenit, yang diterima = limit |
| WA-SINGLE-005 | Setiap aksi keluar dieksekusi tepat sekali di leader, termasuk saat follower timeout atau retry. | Test: request dengan ID sama dikirim dua kali, `SendMessage` palsu terpanggil sekali |
| WA-SINGLE-006 | Aksi yang diteruskan ditolak bila config follower **atau** leader menolaknya (allowlist, readonly, chat allowlist). | Unit test matriks config follower × leader |
| WA-SINGLE-007 | Socket hanya lokal (unix socket di store dir), file 0600 dan dir 0700, tidak pernah TCP. Payload tidak membawa kunci session. | Test permission + test bahwa tidak ada listener TCP; review tipe payload |
| WA-SINGLE-008 | Follower melayani semua tool baca dari DB walau tidak ada leader. | Test: follower tanpa leader menjawab `list_chats`, `list_messages` |
| WA-SINGLE-009 | Saat leader hilang, tepat satu proses mengambil alih, dengan jeda acak dan paling banyak satu `Connect()` per 30 detik per store. | Integration test: kill leader dengan 3 follower, hitung leader baru = 1 dan jarak antar `Connect()` |
| WA-SINGLE-010 | Hanya leader yang menulis event WhatsApp ke DB, menjalankan webhook dan auto-media; tidak ada pesan tersimpan dobel. | Test: event palsu masuk saat ada follower, baris di DB = 1, webhook terpanggil 1× |
| WA-SINGLE-011 | `pair` menolak jalan bila `leader.lock` dipegang proses lain. | Test: pegang lock, jalankan `pair`, exit ≠ 0 tanpa membuka koneksi |

Invariant yang bergantung pada Keputusan terbuka: 004–006 dan 009 berlaku kalau
keputusan 1(a) dan 3(a) disetujui; kalau tidak, ID-nya dihapus, bukan dilemahkan.
