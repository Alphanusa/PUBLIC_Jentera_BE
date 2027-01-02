# Format WebSocket

Ada dua WebSocket. Browser memakai cookie sesi yang sama dengan API, dan header `Origin` wajib sama dengan origin `PUBLIC_URL`. Aplikasi memakai `Authorization: Bearer TOKEN`, tanpa `Origin`. Handshake yang ditolak dijawab HTTP biasa (`401`, `403`, `404`) dengan bentuk error yang sama seperti endpoint lain.

Server mengirim ping setiap 30 detik. Browser menjawabnya sendiri.

| Close code | Arti | Yang dilakukan client |
|---|---|---|
| `1001` | Jentera berhenti atau dimulai ulang | Sambung lagi dengan jeda |
| `4401` | Sesi login berakhir | Buka halaman masuk |
| `4403` | Permission sudah dicabut | Jangan sambung lagi |
| `4404` | Sesi terminal atau servernya dihapus | Tutup tab |
| lainnya | Jaringan putus | Sambung lagi dengan jeda |

## `GET /v1/events`

Pesan text JSON, hanya dari server. User butuh salah satu dari `server:read` atau `session:read`, dan hanya menerima event yang boleh ia lihat.

```json
{ "type": "ready" }
{ "type": "server.updated", "data": { "...": "Server" } }
{ "type": "server.deleted", "data": { "id": "..." } }
{ "type": "session.updated", "data": { "...": "Session" } }
{ "type": "approval.updated", "data": { "...": "Approval" } }
{ "type": "task_list.updated", "data": { "...": "TaskList" } }
{ "type": "ai_account.updated", "data": { "...": "AIAccount" } }
{ "type": "ai_account.deleted", "data": { "id": "..." } }
{ "type": "project.updated", "data": { "id": "..." } }
{ "type": "connection.updated", "data": { "id": "..." } }
{ "type": "connection.deleted", "data": { "id": "..." } }
{ "type": "access_request.updated", "data": { "id": "..." } }
{ "type": "mcp.updated", "data": { "id": "..." } }
{ "type": "git.updated", "data": { "id": "..." } }
{ "type": "skill.updated", "data": { "id": "..." } }
{ "type": "emergency.updated", "data": { "...": "Emergency" } }
{ "type": "notification", "data": { "type": "agent_done", "id": "...", "title": "Agent selesai", "body": "...", "path": "/sesi/..." } }
```

- `data` berisi objek utuh, sama dengan skema di `api/openapi.yaml`. Event yang sama dipakai saat objek baru dibuat.
- `server.updated` juga dikirim saat link instalasi dipakai, yaitu saat `enrollment.used_at` terisi.
- Event tidak disimpan. Setiap menerima `ready`, termasuk setelah sambung ulang, ambil ulang daftar lewat HTTP.
- `server.*` butuh `server:read`. `session.updated`, `approval.updated`, `emergency.updated`, `task_list.updated`, `ai_account.*`, dan `project.updated` butuh `session:read`. `connection.*`, `access_request.updated`, `mcp.updated`, `git.updated`, dan `skill.updated` butuh `mcp:manage`.
- `project.updated`, `connection.*`, `access_request.updated`, `mcp.updated`, `git.updated`, dan `skill.updated` (juga saat dihapus) hanya berisi `id`, karena isi lengkapnya berbeda untuk setiap user. Ambil ulang datanya lewat HTTP.
- `ai_account.updated` tidak berisi `can_manage` dan `can_use`; pertahankan nilai yang lama.
- Setiap perubahan satu tugas mengirim `task_list.updated` untuk seluruh daftarnya.
- `notification` berisi hal yang sama dengan [notifikasi di HP dan browser](aplikasi.md#notifikasi), untuk aplikasi desktop yang tidak punya layanan push. Hanya sampai ke user yang dituju, dan semua jenisnya dikirim. Aplikasi yang memilih mana yang ditampilkan. Notifikasi yang terlewat saat koneksi putus tidak dikirim ulang.
- Login akun AI tidak punya event. Panggil `GET /v1/ai/logins/{id}` setiap 2 detik selama layarnya terbuka.

## `GET /v1/sessions/{id}/terminal`

Butuh `session:read`. Mengetik dan mengubah ukuran butuh `session:control` dan harus sedang memegang kendali.

Query untuk sambung ulang, keduanya opsional:

| Query | Isi |
|---|---|
| `stream` | `stream` dari pesan `hello` sebelumnya |
| `after` | Offset byte berikutnya yang belum diterima |

### Dari server

Pesan **binary** adalah output terminal: 8 byte pertama adalah offset byte pertamanya (unsigned, big-endian), sisanya byte mentah untuk `terminal.write()`. Offset berikutnya adalah offset itu ditambah panjang data. Potongan bisa memotong karakter UTF-8, jadi tulis sebagai `Uint8Array`, bukan string.

Pesan **text** adalah JSON:

```json
{ "type": "hello", "stream": "0190...", "offset": 18231, "end": 20480, "reset": false, "session": { "...": "Session" } }
{ "type": "session", "session": { "...": "Session" } }
{ "type": "reset", "offset": 2097152, "end": 4194304 }
{ "type": "error", "code": "not_in_control", "message": "..." }
```

- `hello` selalu menjadi pesan pertama. `offset` adalah offset output pertama yang akan dikirim. Kalau `reset` bernilai true, output tidak menyambung dari yang sudah tampil, jadi panggil `terminal.reset()` dulu.
- `end`, di `hello` dan `reset`, adalah offset akhir buffer saat pesan itu dibuat. Output sebelum `end` adalah putaran ulang, sesudahnya live. Jangan kirim jawaban otomatis xterm.js (DA, DSR, warna) selama putaran ulang, karena akan masuk sebagai ketikan.
- `session` dikirim setiap kali status, pemegang kendali, atau ukuran terminal berubah, dan paling sering 10 detik sekali selama ada output (untuk `last_activity_at`). Pemegang kendali ada di `session.control.holder`.
- `reset` berarti client terlalu lambat dan sebagian output sudah terbuang dari buffer. Panggil `terminal.reset()`, lalu lanjutkan dari output berikutnya.
- Kode `error`: `not_in_control` (input dibuang karena bukan pemegang kendali), `not_running` (terminal sedang tidak tersambung), `bad_message`. Koneksi tetap terbuka.

### Dari client

Pesan **binary** adalah input mentah, paling besar 64 KiB per pesan. Kirim `new TextEncoder().encode(data)` dari `terminal.onData`.

Pesan **text** hanya satu jenis:

```json
{ "type": "resize", "cols": 120, "rows": 32 }
```

- `cols` 2 sampai 500, `rows` 1 sampai 200. Hanya ukuran dari pemegang kendali yang dipakai. Pengamat memakai `session.cols` dan `session.rows`.
- Menutup WebSocket hanya berhenti mengamati. Terminal tetap berjalan, dan kendali tidak lepas.
