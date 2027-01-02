# Jentera Backend

API Jentera, ditulis dengan Go, [Fiber](https://gofiber.io/) v3, dan PostgreSQL. Tahap pertama ini berisi:

- **Login** lewat Logto atau penyedia OpenID Connect lain, dengan permission yang dicek di backend.
- **Tambah server** lewat [Jentera Agent](https://github.com/Alphanusa/PUBLIC_Jentera_Agent): satu link instalasi sekali pakai, lalu fingerprint server dicocokkan.
- **Terminal live** lewat SSH: shell biasa milik user `jentera`, boleh beberapa sekaligus, dan tetap berjalan saat browser ditutup.
- **Komputer Windows dan Linux** yang menghubungi Jentera sendiri lewat aplikasi desktop, tanpa port terbuka.
- **File** di server lewat SFTP: lihat, cari, ubah, unggah sampai 10 GiB, dan unduh.
- **Rekaman terminal**, terenkripsi, bawaan disimpan 7 hari. Yang direkam hanya output, bukan ketikan.
- **Notifikasi** ke HP dan browser saat ada izin sudo atau permintaan akses AI yang menunggu.
- **Stop darurat** untuk semua AI dan semua izin sudo.
- **Izin sudo**: setiap command root menunggu persetujuan, dan persetujuan ditandatangani untuk command itu saja. Program yang bertanya, misalnya `docker run -it` atau `passwd`, dijalankan dengan `jentera-sudo -t`.
- **MCP** untuk ChatGPT, Claude, Codex, dan Claude Code: server, terminal, command, file, dan tugas. Jentera mengurus sendiri login koneksinya, dan setiap koneksi punya izin sendiri. Panduannya di [`docs/mcp.md`](docs/mcp.md).
- **Codex dan Claude Code** resmi di server, dengan beberapa akun, login lewat link, serta pemakaian dan limit per akun.
- **Tugas**: AI yang memimpin membagi pekerjaan, memilih akun dan model, dan Jentera menjalankannya berurutan, juga setelah chat-nya ditutup.
- **Batas pekerjaan berat** per server: berapa build dan tes penuh yang boleh berjalan bersamaan dari semua project. Sisanya antre.
- **Audit** untuk semua tindakan di atas.

## Mencoba tanpa Logto dan tanpa server

Butuh Go 1.27+, Docker, dan Linux (container-nya memakai jaringan host).

```bash
make mock
```

Perintah itu menjalankan API bersama penyedia login tiruan (tanpa password, tinggal pilih orangnya), satu server SSH tiruan di container, dan database sementara. `Ctrl+C` menghentikan dan menghapus semuanya. Lalu:

1. Jalankan [frontend](https://github.com/Alphanusa/PUBLIC_Jentera_FE) di `http://localhost:5173` dengan `JENTERA_API=http://localhost:8080`.
2. Masuk sebagai `admin`. Tambah server dengan host `127.0.0.1` dan port `2222`.
3. Jalankan perintah instalasinya di server tiruan: `docker exec -it jentera-mock-server bash`, lalu tempel perintahnya.
4. Cocokkan fingerprint di web, lalu buka terminal. Coba `jentera-sudo id` untuk melihat permintaan izin.

Alamat web dan port API bisa diganti dengan `PUBLIC_URL=... BIND_PORT=... make mock`.

Penyedia tiruan adalah program terpisah di `test/mock` dan tidak ikut di image Docker. API sendiri tidak punya mode tiruan: tanpa penyedia login yang asli, tidak ada yang bisa masuk.

## Memasang

### 1. Login

Jentera tidak menyimpan password atau daftar user. Semuanya diatur di Logto.

Di Logto Console, dengan `https://jentera.contoh.id` diganti alamat Jentera milikmu:

1. **API resources**: buat resource dengan identifier `https://jentera.contoh.id`, sama persis dengan `PUBLIC_URL` dan tanpa `/` di akhir. Tambahkan permission ini:

   | Permission | Boleh |
   |---|---|
   | `server:read` | Melihat server |
   | `server:write` | Menambah, mengubah, dan menghapus server |
   | `session:read` | Melihat terminal, permintaan izin, dan audit |
   | `session:control` | Membuka terminal, mengetik, mengambil kendali, mengakhiri |
   | `sudo:approve` | Mengizinkan atau menolak command root |
   | `settings:manage` | Mengubah pengaturan bersama |
   | `mcp:manage` | Menyambungkan aplikasi AI lewat MCP, dan mengatur koneksinya sendiri |
   | `admin` | Semuanya, termasuk yang ditambahkan nanti |

2. **Roles**: buat role untuk user, misalnya "Jentera Admin" dengan permission `admin`, lalu berikan ke dirimu sendiri. Akun tanpa satu pun permission di atas tidak bisa masuk.
3. **Applications**: buat aplikasi jenis **Traditional web**, lalu isi:
   - Redirect URI: `https://jentera.contoh.id/v1/auth/callback`
   - Post sign-out redirect URI: `https://jentera.contoh.id/masuk`
4. Salin App ID dan App secret aplikasi itu, beserta alamat issuer-nya, ke `.env`:

   ```bash
   PUBLIC_URL=https://jentera.contoh.id
   OIDC_ISSUER=https://ALAMAT-LOGTO/oidc
   OIDC_CLIENT_ID=...
   OIDC_CLIENT_SECRET=...
   ```

Perubahan role berlaku paling lama sekitar `PERMISSION_CHECK_MINUTES` (bawaan 15 menit). Akun yang kehilangan semua permission langsung keluar, dan terminal yang ia lihat ditutup.

**Verifikasi ulang sebelum izin sudo** bisa dinyalakan di pengaturan Jentera, dengan dua tingkat: metode apa pun (`basic`) atau passkey/2FA (`mfa`). Fitur ini butuh penyedia login yang mendukung `acr_values` dan `max_age`. Saat dinyalakan, Jentera langsung mencobanya, dan sakelarnya tidak menyala kalau penyedia login tidak mendukung.

Login sudah berjalan dengan Logto sungguhan. Tes otomatisnya memakai penyedia tiruan, dan verifikasi ulang belum dicoba dengan Logto sungguhan.

Penyedia lain bisa dipakai kalau access token-nya berupa JWT dengan `aud` berisi `OIDC_RESOURCE` dan permission di claim `scope`.

### 2. Jalankan

```bash
cp .env.example .env
openssl rand -base64 48      # untuk SECRET_KEY
cp docker-compose.example.yml docker-compose.yml
docker compose up -d
```

Compose mengambil image jadi dari GitHub Container Registry: `ghcr.io/alphanusa/jentera-backend` dan `ghcr.io/alphanusa/jentera-frontend`, keduanya untuk linux/amd64. Server hanya butuh `docker-compose.yml` dan `.env`, tanpa clone repo. CI membuat image baru setiap ada perubahan di branch utama. Untuk memperbarui:

```bash
docker compose pull && docker compose up -d
```

Setiap image juga punya tag berupa SHA commit-nya. Untuk memakai versi tertentu, ganti `latest` dengan SHA itu.

- **Simpan salinan `SECRET_KEY`.** Kunci SSH semua server dienkripsi dengannya. Kalau hilang atau diganti, semua server harus dipasang ulang.
- **Jalankan satu Jentera saja untuk satu database.** Koneksi SSH dan terminal ada di dalam prosesnya.
- Migration berjalan sendiri saat API mulai.
- **Jangan menamai service backend dengan nama umum seperti `app`.** Dokploy dan alat sejenis memasukkan `web` ke jaringan yang dipakai bersama project lain. Di sana nama umum bisa mengarah ke container project lain, dan semua path API menjawab 502. Kalau namanya diganti, sesuaikan juga `API_URL` di service `web`.

**Pindah dari compose lama yang memakai nama `app`.** Compose lama tetap jalan, jadi pindah hanya perlu kalau namanya bentrok. Hentikan yang lama sebelum mengganti `docker-compose.yml`:

```bash
docker compose down          # tanpa -v, supaya database tidak ikut terhapus
# ganti docker-compose.yml dengan yang baru, lalu:
docker compose up -d
```

Kalau file langsung diganti lalu `docker compose up -d` dijalankan, container `app` yang lama tetap hidup di samping `jentera-api`, dan dua backend memakai database yang sama. Di Dokploy, hentikan dulu compose-nya, lalu pastikan container `app` milik Jentera sudah tidak ada setelah deploy.

### 3. Reverse proxy

Proxy menerima HTTPS untuk `PUBLIC_URL` dan mengirim semuanya ke `127.0.0.1:8080`, yaitu service `web`. Service itu menyajikan halaman web dan meneruskan path API (`/v1`, `/s`, `/agent`, `/mcp`, `/oauth`, dan `/.well-known/oauth-*`) ke backend. `/v1/events`, `/v1/sessions/{id}/terminal`, dan `/v1/agent/connect` memakai WebSocket. Contoh nginx:

```nginx
location / {
    proxy_pass http://127.0.0.1:8080;
    proxy_http_version 1.1;
    proxy_set_header Host $host;
    proxy_set_header Upgrade $http_upgrade;
    proxy_set_header Connection $connection_upgrade;  # dari map $http_upgrade
    # Timpa, jangan tambahkan: API memercayai header ini sebagai IP client.
    proxy_set_header X-Real-IP $remote_addr;
    proxy_read_timeout 120s;                          # ping dikirim setiap 30 detik
    client_max_body_size 5m;
}
```

```bash
TRUSTED_PROXY_HEADER=X-Real-IP
TRUSTED_PROXIES=172.16.0.0/12   # jaringan Docker, tempat service web; dipisah koma
```

Tanpa `TRUSTED_PROXIES`, siapa pun yang bisa membuka port API langsung bisa memalsukan IP-nya. Jangan membuka port `web`, port API, dan `METRICS_PORT` langsung ke internet. Pasang HSTS di proxy.

ChatGPT dan Claude di web harus bisa membuka `/mcp`, `/oauth/token`, `/oauth/register`, `/oauth/revoke`, dan `/.well-known/oauth-*` dari internet. Halaman lain, termasuk login dan persetujuan koneksi, dibuka dari browser user, jadi boleh tetap di VPN.

### 4. Tambah server

Tambah server di web, jalankan perintah instalasinya sebagai root di server itu, lalu cocokkan fingerprint yang ditampilkan script dengan yang ditampilkan web. Link instalasi berlaku 15 menit dan hanya sekali.

Satu server bisa dipakai beberapa Jentera, masing-masing dengan kuncinya sendiri. `JENTERA_NAME` adalah nama yang terlihat oleh pemilik server, dan bawaannya host dari `PUBLIC_URL`. Mencabut satu Jentera memutus koneksi SSH semuanya sebentar, lalu Jentera lain tersambung lagi sendiri. Cara melihat dan mencabutnya ada di [dokumentasi Jentera Agent](https://github.com/Alphanusa/PUBLIC_Jentera_Agent/blob/master/docs/uji-coba.md).

PC Windows didaftarkan dari aplikasi Jentera di PC itu, setelah login. Agent di PC yang menghubungi Jentera, jadi tidak ada port yang dibuka. Isi `APPS_URL` dengan halaman unduhan aplikasinya supaya web bisa menampilkannya.

Pasang `tmux` di server supaya terminal tetap hidup saat koneksi putus atau Jentera dimulai ulang. Tanpa `tmux`, terminal tetap bisa dipakai, tetapi berakhir dalam dua keadaan itu.

### 5. Hubungkan GitHub

Di halaman Koneksi, tekan "Hubungkan GitHub", lalu pilih repo di GitHub. Setelah itu git di semua server dan komputer sudah login, tanpa token atau kunci SSH di sana. Isi nama organisasi kalau repo-nya milik organisasi; hanya pemilik organisasi itu yang bisa membuat app-nya. Penjelasannya ada di [`docs/github.md`](docs/github.md).

Server membutuhkan `curl`, dan Jentera harus bisa membuka `api.github.com`. GitHub tidak perlu bisa membuka Jentera, jadi `PUBLIC_URL` boleh di belakang VPN.

## Kontrak API

- HTTP: [`api/openapi.yaml`](api/openapi.yaml). Dengan `APP_ENV=development`, tampilannya ada di `/docs`.
- WebSocket: [`docs/websocket.md`](docs/websocket.md).
- Aplikasi Android dan desktop: [`docs/aplikasi.md`](docs/aplikasi.md).
- Agent Windows: [`docs/agent-windows.md`](docs/agent-windows.md).
- MCP untuk aplikasi AI: [`docs/mcp.md`](docs/mcp.md).
- GitHub untuk semua terminal dan agent: [`docs/github.md`](docs/github.md).

Tes di `internal/router` gagal kalau ada route yang tidak tertulis di `openapi.yaml`, atau sebaliknya. Operasi yang sudah disepakati tetapi belum dibuat ditandai `x-planned`.

## Susunan kode

```
core/                 Inti: semua yang tidak butuh HTTP, login, atau database tertentu
├── server/           Daftar server, kunci, koneksi SSH, koneksi dari PC Windows, pemeriksaan kesiapan
├── terminal/         Terminal di server Linux (tmux) dan PC Windows (Agent), buffer output, kendali
├── approval/         Permintaan izin sudo dan tanda tangannya
├── emergency/        Stop darurat
├── files/            File di server lewat SFTP
├── connection/       Koneksi MCP, izinnya, chat, dan project
├── mcp/              Tool MCP
├── git/              GitHub App milik user, dan token git untuk terminal dan agent
├── role/             Panduan bawaan: tugas dan batas leader dan worker
├── skill/            Skill milik user untuk leader dan worker
├── action/           Command tanpa terminal dan catatan langkah AI
├── ai/               Akun Codex dan Claude Code, login, limit, dan agent yang berjalan
├── task/             Tugas dari AI yang memimpin, dan antreannya
├── wake/             Kabar untuk chat yang pekerjaannya siap, dan webhook-nya
├── audit/            Catatan audit
└── permission/       Nama permission
local/                Workspace Lokal: Jentera di dalam aplikasi desktop, satu user tanpa login
internal/             HTTP, login, dan database
├── modules/oauth/    Server OAuth untuk koneksi MCP
├── modules/auth/     Login OpenID Connect, sesi web, pengecekan permission
├── modules/*/        controller (HTTP, WebSocket) dan repository (PostgreSQL) untuk setiap bagian inti
├── sqlite/           Database workspace Lokal: menerjemahkan SQL PostgreSQL ke SQLite
├── common/           Env, database, cache, log, middleware
└── router/           Menyambungkan semuanya
cmd/api, cmd/migration
db/migrations/        Satu schema PostgreSQL per modul
test/mock, test/e2e   Penyedia login dan server tiruan, serta uji dari ujung ke ujung
```

Aturan `core/`:

- Tidak mengimpor HTTP framework, Logto, PostgreSQL, atau apa pun dari `internal/`. Ada tes yang menjaganya.
- Penyimpanan ditulis sebagai interface di setiap paket. Implementasi PostgreSQL ada di `internal/modules/*/repository`.
- Pelakunya datang dari context (`core.WithActor`). Pengecekan permission dilakukan pemanggil, sebelum memanggil inti.
- Tabel inti menyimpan ID dan nama pelaku, tanpa foreign key ke tabel user.

Workspace Lokal memakai controller dan repository yang sama dengan server. SQL-nya tetap ditulis untuk PostgreSQL, tetapi harus bisa jalan di SQLite: tanpa `DISTINCT ON`, `FOR UPDATE`, atau operator JSON selain `->` dan `->>`. Kalau `db/migrations` mengubah tabel inti, tambahkan migrasi yang sama di `internal/sqlite/migrations`. Tes di `internal/sqlite` gagal kalau tabelnya berbeda.

## Keamanan

- Kunci login SSH dan kunci penanda tangan izin berbeda untuk setiap server, dan dienkripsi (AES-256-GCM) di database.
- Host key dicek pada setiap koneksi. Kalau berubah, koneksi berhenti sampai user mencocokkan fingerprint yang baru.
- Izin sudo ditandatangani saat dikirim, untuk byte permintaan persis seperti yang diterima. Izin ditahan kalau file keamanan di server bisa diubah user `jentera`.
- Semua terminal di satu server memakai user OS yang sama. Karena itu asal sesi di permintaan izin (`session`, `session_check`) hanya petunjuk, bukan bukti.
- Kalau server dipakai beberapa Jentera, AI dari Jentera lain juga memakai user OS itu. Permintaan untuk Jentera lain ditolak, dan "Selalu izinkan" hanya berlaku kalau `session_check` bernilai `match`. Selain itu, permintaannya tetap menunggu jawaban orang. Jentera yang harus benar-benar terpisah membutuhkan server lain.
- Aplikasi Android dan desktop login ke server Jentera lewat browser sistem dan mendapat token sendiri. Setiap perangkat bisa dikeluarkan. Alurnya ada di [docs/aplikasi.md](docs/aplikasi.md).
- Workspace Lokal tidak punya login dan tidak membuka port. Siapa pun yang memakai akun komputer itu adalah penggunanya. Script instalasinya dikirim dari komputer user lewat SSH, karena server tidak bisa menghubungi komputer itu.
- Stop darurat menolak semua AI dan semua `sudo`, termasuk yang punya izin permanen, sampai admin mengizinkannya lagi. Keadaan ini tetap berlaku setelah Jentera dimulai ulang.
- Cookie login `HttpOnly` dan `SameSite=Lax`. Permintaan yang mengubah data dan semua WebSocket wajib membawa `Origin` yang sama dengan `PUBLIC_URL`.
- Kunci GitHub App dienkripsi di database dan tidak pernah dikirim ke server. Git di server hanya mendapat token untuk satu repo, yang berlaku paling lama satu jam.
- Output terminal disimpan di memori saja, 2 sampai 4 MiB terakhir per terminal.

## Mengembangkan

```bash
make test            # tanpa database; tes repository dilewati
make test-postgres   # dengan PostgreSQL sementara (butuh binary server PostgreSQL)
make e2e             # semuanya, dengan sshd dan Jentera Agent asli di container (butuh Docker)
make agent           # membuat file agent/ yang dibutuhkan make run-api
make run-migration ARGS="create server add_field"
```

Versi Jentera Agent ditentukan `go.mod`. Untuk memperbaruinya: `go get github.com/alphanusa/public_jentera_agent@master`, lalu `make e2e`. Pesan commit mengikuti Conventional Commits. Semua pengaturan dijelaskan di [`.env.example`](.env.example).

## Starter pack

Repo ini memakai [Vibe Code Starter Pack](https://github.com/Alphanusa/INTERNAL_Vibe_Code_Starter_Pack) untuk Claude Code: skill, subagent, dan hook ada di `.claude/`, dan aturan sesinya ada di [`CLAUDE.md`](CLAUDE.md). Pasang dulu tool di laptop (Git Bash di Windows, Node.js, jq, dan `pipx install graphifyy==0.9.90`; rinciannya di README starter pack), lalu buka Claude Code di repo ini, percayai foldernya, dan jalankan `/hooks` untuk memastikan hook terdaftar.
