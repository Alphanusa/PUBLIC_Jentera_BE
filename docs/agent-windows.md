# Koneksi Agent di komputer user

Dokumen ini berlaku untuk komputer Windows dan untuk "Komputer ini" di Linux. Bedanya ada di bagian [Linux](#linux).

Agent berjalan sebagai aplikasi biasa di akun yang sedang dipakai, dan menghubungi Jentera. Tidak ada port yang dibuka di PC dan OpenSSH tidak dipakai.

Di dalam koneksi itu, Jentera dan Agent memakai protokol SSH sebagai format pesan: Agent memegang sisi server, dan Jentera sisi client. Dengan begitu, terminal, file, dan command memakai kode yang sama dengan server Linux, dan keduanya saling membuktikan identitas dengan key.

| Key | Dibuat di | Private key | Dipakai untuk |
|---|---|---|---|
| Key PC (Ed25519) | PC, saat didaftarkan | Hanya di PC | Host key SSH. Jentera menolak key lain |
| Key login (Ed25519) | Jentera, satu per server | Hanya di Jentera, terenkripsi | Agent hanya menerima key ini, dan menolak semua cara login lain |

## Pendaftaran PC

Tidak ada kode pairing. User sudah login di aplikasi Jentera di PC itu, dan login itulah yang mendaftarkannya. Cara login ada di [aplikasi.md](aplikasi.md).

1. Aplikasi membuat key PC. Private key-nya tidak pernah keluar dari PC.
2. Aplikasi meminta nama dan deskripsi PC, lalu memanggil `POST /v1/servers` dengan `platform` (`windows` atau `linux`), `name`, `description`, dan `public_key`. Aturannya sama dengan server Linux, dan keduanya bisa diubah nanti lewat `PATCH /v1/servers/{id}`. User butuh `server:write`.
3. `data.agent` di jawabannya berisi ID dan nama Jentera, `server_id`, dan `login_key`. Simpan semuanya, lalu buka koneksi di bawah. `login_key` tidak pernah berubah.

Koneksi tidak memakai login user: setelah didaftarkan, PC membuktikan diri dengan key-nya, jadi tetap tersambung setelah user logout. Menghapus server di Jentera mencabut PC itu. Menonaktifkannya memutus koneksinya sampai diaktifkan lagi.

Kalau key PC hilang, misalnya setelah dipasang ulang, buat key baru dan panggil `PUT /v1/servers/{id}/agent-key`. Key lama langsung tidak berlaku.

## Koneksi

`GET /v1/agent/connect?server_id=ID`, WebSocket tanpa cookie dan tanpa `Origin`. Semua pesan **binary** disambung menjadi satu aliran byte; batas antar pesan tidak berarti apa-apa. Satu pesan paling besar 64 KiB. Di atas aliran itu langsung berjalan SSH, dan Jentera yang memulai sebagai client.

- User SSH selalu `jentera`. Agent mengabaikannya.
- Jentera mengirim ping WebSocket setiap 30 detik, dan `keepalive@openssh.com` setiap 15 detik yang harus dijawab, juga dengan penolakan.
- Koneksi kedua untuk server yang sama menggantikan yang pertama, setelah key-nya terbukti benar.
- Kalau putus, sambung lagi dengan jeda 1 detik yang berlipat sampai 1 menit, ditambah angka acak.

| Jawaban atau close code | Arti | Yang dilakukan Agent |
|---|---|---|
| HTTP `404` dengan `error` `server_not_found`, atau `4404` | Server dihapus di Jentera | Berhenti, tawarkan mendaftarkan PC lagi |
| `4403` | Server dinonaktifkan | Coba lagi setiap menit |
| `4401` | Key PC bukan yang terdaftar | Berhenti, tawarkan mengganti key |
| `4409` | Digantikan koneksi lain | Berhenti sampai user menyambungkan lagi |
| lainnya, termasuk `404` tanpa kode itu | Jaringan, proxy, atau Jentera dimulai ulang | Sambung lagi |

## Yang dilayani Agent

Channel `session` dengan request berikut. Channel dan request lain ditolak.

| Request | Isi |
|---|---|
| `subsystem` `sftp` | SFTP versi 3. Path ditulis `/C:/Users/nama`. `realpath` dari `.` adalah folder home |
| `pty-req` dan `window-change` | Ukuran terminal, sebelum dan sesudah `exec` |
| `exec` | Salah satu command di bawah |

Command `exec` berbentuk `NAMA` atau `NAMA JSON`. Nama yang tidak dikenal keluar dengan kode 127. Error ditulis ke stderr. Field JSON yang tidak dikenal diabaikan.

### `jentera-info`

```json
{ "agent_version": "0.1.0", "hostname": "PC-RUMAH", "username": "PC-RUMAH\\nama", "home": "/C:/Users/nama",
  "project_folder": "/C:/Users/nama/projects",
  "clock": 1798655734, "boot_id": "...", "tools": { "codex": "C:\\...\\codex.cmd", "claude": null, "git": "C:\\..." } }
```

`project_folder` adalah folder tempat AI menaruh pekerjaannya, yang dipilih orang di komputer itu. Agent lama tidak mengirimnya, dan Jentera lalu memakai `projects` di dalam `home`.

`boot_id` berubah setiap Agent mulai dari awal, karena sejak saat itu semua terminal lama sudah tidak ada.

### `jentera-terminal-open JSON`

Butuh `pty-req`. Membuka terminal baru yang dipegang Agent, lalu langsung menyambung seperti `attach` dengan `after` 0.

```json
{ "id": "UUID sesi", "cwd": "/C:/proyek", "command": ["codex"], "env": { "JENTERA_SESSION": "UUID sesi" } }
```

`cwd` kosong berarti home. `command` kosong berarti shell bawaan. Exit code 66 kalau `cwd` tidak ada. Field opsional `name`, `purpose`, dan `holder` hanya untuk ditampilkan di PC.

### `jentera-terminal-attach JSON`

Butuh `pty-req`. `{ "id": "...", "after": 18231 }`. Mengirim output mulai dari offset `after`, atau dari awal buffer kalau bagian itu sudah terbuang, lalu output live. Input dan `window-change` diteruskan ke terminal. Agent menyimpan sedikitnya 1 MiB output terakhir setiap terminal, dan offset dihitung dari byte pertama sejak terminal dibuka.

- Selesai dengan kode 0 kalau terminalnya berakhir, 70 kalau dihentikan orang di PC, dan 69 kalau tidak ada.
- Terminal yang berakhir saat koneksi putus masih bisa di-`attach` selama satu jam: sisa outputnya dikirim, lalu selesai seperti biasa.
- Menutup channel atau putusnya koneksi hanya melepas. Terminal tetap berjalan.

### `jentera-terminal-list`

```json
[ { "id": "...", "title": "PowerShell", "cwd": "/C:/proyek", "cols": 120, "rows": 30, "start": 0, "end": 18231, "origin": "jentera", "local": false } ]
```

Terminal yang masih hidup. `start` dan `end` adalah offset buffer. `origin` bernilai `jentera`, atau `pc` untuk terminal yang dibuka di PC lewat Agent. `local` true selama orang di PC memegang kendali.

### `jentera-terminal-kill JSON`

`{ "id": "..." }`. Mengakhiri terminal beserta semua proses di dalamnya, lalu keluar dengan 0 setelah terbukti berhenti. Kode 69 kalau tidak ada.

### `jentera-terminal-control JSON`

`{ "id": "...", "holder": "Bujank" }`. Dikirim saat pemegang kendali di Jentera berubah karena tindakan orang, dan mengembalikan kendali dari orang di PC. `holder` kosong berarti tidak ada. Tidak pernah dikirim karena AI. Kode 69 kalau terminalnya tidak ada.

### `jentera-run JSON`

Command non-interaktif, misalnya dari MCP. stdout, stderr, stdin, dan exit code diteruskan apa adanya. Menutup channel menghentikan prosesnya beserta turunannya.

```json
{ "argv": ["git", "status"], "cwd": "/C:/proyek", "env": {} }
```

`script` menggantikan `argv` untuk menjalankan teks PowerShell, atau teks sh di Linux.

### `jentera-ai-profiles`

Profil Codex dan Claude Code yang boleh dipakai Jentera ini, dari prioritas tertinggi. Pemilik komputer mengaturnya di aplikasi Jentera, di halaman Komputer ini, terpisah untuk setiap Jentera. Yang tidak diizinkan tidak disebut.

```json
{ "profiles": [
  { "id": "7f0c...", "provider": "claude", "name": "Claude kantor", "own": false, "note": "Jangan sering dipakai", "ask_first": true }
] }
```

- `own` true adalah login yang sudah ada di komputer itu ("Bawaan"), yang dibaca CLI dari tempatnya sendiri. Jentera memakainya, dan tidak pernah mengubahnya.
- Login profil lain ada di folder `.jentera/ai/ID` di home, yang dipakai sebagai `CODEX_HOME` atau `CLAUDE_CONFIG_DIR`. Folder itu dipakai bersama oleh semua Jentera yang diizinkan, jadi cukup login sekali.
- Jentera membacanya setiap kali tersambung, setiap kali Agent mengabarkan perubahan, dan sekali lagi tepat sebelum memulai agent AI. Izin yang dicabut mencegah sesi baru; sesi yang berjalan tidak dihentikan.
- Agent lama menjawab 127. Untuk itu Jentera tetap memakai cara lama: login yang sudah ada langsung muncul dan menyala.
- Daftar ini mengatur apa yang dilakukan Jentera, bukan batas keamanan. AI yang boleh membuka terminal di komputer itu tetap bisa menjalankan CLI sendiri.

## Kendali dari PC

Orang di depan PC bisa mengambil kendali terminal yang dibuka Jentera. Setiap kali ia mengambil, melepas, atau mengubah ukurannya, Agent membuka channel `jentera-control@jentera` dengan data tambahan:

```json
{ "id": "...", "local": true, "cols": 120, "rows": 30 }
```

Jentera menerima lalu langsung menutup channel itu, dan melepas pemegang kendali di Jentera. Selama `local` true, Agent membuang input dan `window-change` dari Jentera.

## Setelan yang berubah di PC

Kalau orang di komputer itu mengganti sesuatu yang dilaporkan `jentera-info`, misalnya folder project, Agent membuka channel `jentera-changed@jentera` tanpa data. Jentera menerima lalu langsung menutup channel itu, dan menjalankan `jentera-info` lagi.

## Terminal yang dibuka di PC

Belum dibuat di Agent. Bagian ini berlaku setelah ada.

Terminal yang dibuka user lewat Agent di PC-nya juga tampil di Jentera. Agent membuka channel `jentera-terminal@jentera` dengan data tambahan JSON yang bentuknya sama dengan satu isi `jentera-terminal-list`. Jentera menerima lalu langsung menutup channel itu, membuat sesi dengan `origin: pc`, dan menyambung dengan `attach`. Setelah tersambung ulang, Jentera memakai `jentera-terminal-list`, jadi Agent tidak perlu mengumumkan lagi.

- `id` dibuat Agent sebagai UUID acak.
- Input dari PC dan dari Jentera masuk ke terminal yang sama. Ukurannya mengikuti `window-change` terakhir, dari sisi mana pun.
- Terminal lain di PC, dan riwayat Codex atau Claude Code, tidak dibaca.

## Linux

Pendaftaran, koneksi, command, dan exit code sama. `public_key` di `POST /v1/servers` yang membedakannya dari server Linux biasa.

- Path adalah path POSIX biasa, misalnya `/home/nama/proyek`, dan SFTP melayani `chmod`.
- `script` di `jentera-run` dijalankan dengan `/bin/sh -c`.
- Menyalin file dan menghapus folder memakai `cp` dan `rm` lewat `jentera-run`.
- Shell bawaan terminal adalah shell milik user. tmux tidak dibutuhkan, karena Agent yang memegang terminal.
- Izin sudo Jentera tidak berlaku, jadi `sudo` selalu `off`. Agent menolak dijalankan sebagai root.

## Socket untuk git

Setelah tersambung, Jentera mengirim permintaan global `streamlocal-forward@openssh.com` untuk `HOME/.jentera/JENTERA_ID.git.sock`, dengan `HOME` dari `jentera-info`. Agent membuka socket Unix di sana, hanya untuk path itu, dan meneruskan setiap koneksi lewat channel `forwarded-streamlocal@openssh.com`. Socket itu ditutup dan dihapus saat koneksi ke Jentera berakhir.

Git di terminal memakainya untuk meminta token GitHub. Cara kerjanya ada di [`github.md`](github.md). Agent lama menolak permintaan itu, dan git di sana bekerja seperti tanpa Jentera.

## Administrator

Agent menolak dijalankan sebagai Administrator. Command yang membutuhkannya memunculkan UAC di PC. Karena itu `sudo` untuk server Windows selalu `off`.
