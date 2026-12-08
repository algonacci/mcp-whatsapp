# Roadmap Next mcp-whatsapp

Disetujui untuk implementasi. Acuan scope ada di [ROADMAP.md](../ROADMAP.md).

## Tujuan

Kerjakan item #8–#15 dengan satu binary MCP lokal lewat stdio, anti-ban, dan privacy first. Pembacaan rutin mengikuti chat allowlist dan mengambil data dari SQLite. Operator membuka akses secara eksplisit untuk aksi baru yang menyentuh WhatsApp. Nilai yang datang dari WhatsApp tetap diperlakukan sebagai data tak tepercaya, termasuk teks, nama kontak, metadata media, dan hasil transkripsi.

## Aktor dan alur

- **Operator** memilih profil dan chat yang diizinkan. Aksi baru ke WhatsApp memerlukan opt-in operator, chat atau target yang disebut eksplisit, dan pemeriksaan izin. Aksi admin berdampak meminta konfirmasi langsung melalui host MCP.
- **Proses leader** memegang satu koneksi WhatsApp per store. Untuk permintaan yang diteruskan, follower dan leader masing-masing memeriksa scope dan mode read-only. Usulan batas per store adalah satu backfill per 60 detik, tiga poll per 60 detik, dan satu aksi admin ke WhatsApp per 60 detik. Batas tambahan ini tetap aktif ketika pembatas kirim umum dinonaktifkan. Leader menentukan apakah permintaan boleh dikirim, termasuk setelah takeover.
- **Agent pembaca** memakai tool berbasis SQLite atau `digest --chat` yang tetap lokal, read-only, dan terbatas ke satu chat. Output menunjukkan mana isi pesan yang berasal dari luar dan mana status yang dihasilkan server.
- **Maintainer** mengerjakan satu PR per item. Urutan yang diusulkan adalah hardening output (#14), profil (#12), kemasan lokal (#13), dan unread (#15), lalu backfill (#8) dan poll (#9), kemudian aksi admin (#10–#11). Pengujian rutin memakai fixture SQLite, klien simulasi, dan transport stdio lokal.

## Perilaku per item

| Item | Perilaku yang diusulkan |
|---|---|
| **#8 History backfill per chat** | Operator meminta maksimal 50 pesan lebih lama dari pesan tertua yang tersimpan pada satu chat yang diizinkan. Satu permintaan aktif pada satu waktu per store, dengan jeda minimal 60 detik yang bertahan ketika leader berganti. Tool melaporkan permintaan diterima, belum ada hasil, atau tidak dapat dipastikan terkirim sesuai bukti. Hanya hasil yang bisa dicocokkan ke chat dan permintaan aktif yang masuk SQLite, sampai jumlah yang diminta dan dengan deduplikasi per chat dan ID pesan. Backfill memakai jalur simpan lokal sehingga webhook, auto-media, dan auto-transcribe tidak dipicu. |
| **#9 Poll dan tally** | `send_poll` menerima satu tujuan yang diizinkan, pertanyaan, opsi unik, dan jumlah pilihan valid. Setiap panggilan mengirim satu poll melalui leader. Tool tally membaca agregat lokal per opsi dan mengikuti chat allowlist. Satu pemilih punya satu keadaan suara terkini, termasuk perubahan pilihan dan pencabutan. Poll lama atau vote yang tak bisa didekripsi diberi status cakupan yang jujur. Identitas pemilih disimpan sebatas kebutuhan deduplikasi lokal dan hasil tool berupa agregat. |
| **#10 Kelola grup** | Ubah nama, ubah topik, tambah atau keluarkan maksimal lima peserta per operasi, dan tinggalkan satu grup yang diizinkan. Usulan konfirmasinya memakai MCP elicitation pada host yang mendukung interaksi operator. Host menampilkan profil, JID grup, aksi, dan perubahan atau peserta yang dituju untuk disetujui. Leader menerapkan scope, rate limit, dan prasyarat admin atau keanggotaan yang relevan. Jika WhatsApp mengembalikan hasil parsial, tool menampilkan status per peserta sesuai respons. |
| **#11 Blokir kontak dan hapus chat** | Blokir satu kontak eksplisit melalui leader setelah operator menyetujui identitas dan cakupan aksinya di host. Usulan untuk hapus chat adalah menghapus data chat pada store profil yang dipilih, termasuk pesan, indeks, transkrip, dan cache media, setelah konfirmasi yang merinci dampaknya. Pengiriman ulang pesan yang mendahului batas penghapusan tidak memulihkan isi lama ke store yang sama. Pesan baru tetap bisa masuk. Hasil ekspor yang pernah dibuat merupakan salinan terpisah. Mode hapus lokal atau sinkronisasi ke WhatsApp perlu keputusan owner. |
| **#12 Multi-akun** | Opsi global `--profile <nama>` berlaku konsisten untuk mode server, `pair`, dan `digest`. Tanpa flag, resolusi store tetap seperti sekarang. Profil eksplisit punya subdirektori sendiri di bawah store dasar, termasuk sesi, SQLite, lock, socket, media, ekspor, dan kuota. Nama profil divalidasi sebelum membuka file. Satu akun aktif per store profil, dengan satu leader untuk setiap store. |
| **#13 Kemasan instalasi** | Sediakan paket `.mcpb` dari binary rilis yang cocok untuk platform dengan manifest yang meluncurkan proses stdio lokal. Bundle berisi binary dan metadata distribusi. Pairing tetap dilakukan oleh operator di perangkatnya. Usulan scope adalah MCPB lokal dan distribusi lewat GitHub Releases. Listing Smithery menunggu jalur yang mendukung distribusi lokal. [MCP Bundles, sebelumnya DXT](https://blog.modelcontextprotocol.io/posts/2025-11-20-adopting-mcpb/) · [Perubahan layanan Smithery](https://www.smithery.ai/future) |
| **#14 Output yang menandai data tak tepercaya** | Server utama dan digest menandai isi pesan, kutipan, caption, transkrip, nama yang datang dari WhatsApp, serta metadata media sebagai data tak tepercaya. Field pesan tetap string JSON yang valid. Usulan batasnya 2.000 code point Unicode per field teks bebas dan 64 KiB per respons teks yang membawa pesan, dengan penanda saat dipotong. Label media menyebut tipe dan keberadaan attachment. Batas output tidak mengubah data di SQLite atau format file ekspor lokal. |
| **#15 Unread dan mention** | Simpan state unread lokal untuk pesan masuk yang terpantau. Gunakan event baca dari akun sendiri atau hasil `mark_read` yang sukses, dengan identitas akun dan chat yang sesuai. Mention dideteksi dari metadata WhatsApp yang cocok dengan akun aktif, termasuk alias lokal yang dikenal. Screenshot menampilkan badge hanya untuk state yang diketahui, mengikuti allowlist. Histori hasil backfill tidak dihitung sebagai pesan baru. |

## Contoh konkret

| Situasi | Hasil yang diharapkan |
|---|---|
| Chat meminta agent menjalankan perintah yang tertulis di pesan | Tool mengembalikan teks sebagai field data tak tepercaya. Teks itu tidak mengubah pengaturan, izin, atau status persetujuan. |
| Follower mencoba backfill ketika leader memblokir chat tersebut | Permintaan ditolak sebelum ada lalu lintas ke WhatsApp. |
| Leader berhenti saat mengirim poll dan hasilnya tidak diketahui | Tool melaporkan status tidak pasti dan follower tidak mengirim ulang otomatis. |
| Klien tidak mendukung konfirmasi host atau pengguna membatalkan aksi admin | Permintaan berhenti sebelum mutasi atau penghapusan dilakukan. Field seperti `confirm: true` bukan bukti persetujuan. |
| Operator membuka dua MCP client dengan `--profile kerja` dan satu dengan `--profile pribadi` | Kedua client kerja berbagi satu leader pada store kerja. Profil pribadi memakai sesi dan database sendiri. |
| Pesan lama ada di SQLite dan status bacanya belum pernah disinkronkan | Badge unread dibuat dari state yang diketahui. Server tidak mengasumsikan histori lama belum dibaca. |

## Di luar scope

- Server HTTP, proxy WhatsApp, hosting sesi, dan pengiriman arsip pesan atau kredensial ke registry.
- Bulk send, bulk admin lintas grup, polling WhatsApp berkala, retry otomatis atas mutasi yang hasilnya tidak pasti, dan impor ulang seluruh histori.
- GitHub Actions, upload rilis publik dari pengujian, serta penggunaan akun produksi atau chat pribadi sebagai fixture.

## Aturan

Lihat [invariants.md](invariants.md) untuk batas anti-ban, privasi, dan pemeriksaan penerimaan per fitur.

## Keputusan disetujui

1. **Cakupan hapus chat (#11).** Hapus data lokal pada profil yang dipilih.
2. **Lookup grup (#10).** `get_group_info` membaca cache. Refresh WhatsApp merupakan aksi eksplisit yang mengikuti opt-in, allowlist, dan kuota.
3. **Distribusi (#13).** MCPB lokal lewat GitHub Releases. Listing Smithery di luar scope ini.
