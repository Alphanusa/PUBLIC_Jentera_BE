# Login dan notifikasi untuk aplikasi

Untuk aplikasi Android, dan aplikasi desktop yang tersambung ke server Jentera. Rincian endpoint ada di [`api/openapi.yaml`](../api/openapi.yaml).

## Login

1. Panggil `GET /v1/info` untuk memastikan alamat yang diisi user adalah Jentera.
2. Buat `code_verifier` (RFC 7636) dan `state` acak. Buka `/v1/auth/app/login` di browser sistem dengan `redirect_uri`, `code_challenge`, `state`, dan `name`.
3. Browser kembali ke `redirect_uri` dengan `code` dan `state`, atau `error` dan `state`. Tolak kalau `state` berbeda.
4. Tukar `code` dan `code_verifier` di `POST /v1/auth/app/token`. Kodenya berlaku satu menit dan hanya sekali.
5. Simpan token di penyimpanan aman milik OS. Kirim sebagai `Authorization: Bearer TOKEN` di semua request, termasuk saat membuka WebSocket.

| Aplikasi | `redirect_uri` |
|---|---|
| Android | `jentera://auth` |
| Desktop | `http://127.0.0.1:PORT/auth`, dengan port bebas (RFC 8252) |

- Request dengan `Authorization` tidak butuh header `Origin`, dan cookie di request itu diabaikan.
- Jawaban `401 unauthenticated` berarti login berakhir. Login berakhir setelah `LOGIN_MAX_DAYS`, saat dikeluarkan dari perangkat lain, atau saat semua permission-nya dicabut di penyedia login.
- Penyedia login selalu meminta user memverifikasi diri di langkah 2, supaya aplikasi lain di perangkat yang sama tidak bisa login diam-diam.

## Konfirmasi ulang untuk sudo

1. `POST /v1/approvals/{id}/approve` dengan `return_to` berisi `redirect_uri` di atas menjawab `403 confirmation_required`.
2. Buka `data.confirmation_url` di browser sistem.
3. Browser kembali ke `return_to` dengan `confirmation_code`, atau `confirmation=KODE` kalau gagal. Kode gagalnya sama dengan di web.
4. Kirim `confirmation_code` ke `POST /v1/auth/app/confirm`. Izin baru diberikan di langkah ini, dan hanya untuk login yang memulainya.

Pengaturan yang butuh konfirmasi memakai cara yang sama lewat `PATCH /v1/settings`.

## Notifikasi

Jentera memakai Web Push standar (RFC 8030, 8291, dan 8292), untuk browser maupun aplikasi. Android memakai UnifiedPush, jadi tidak butuh project Firebase.

1. Ambil `public_key` dari `GET /v1/push`.
2. Daftarkan langganan di `POST /v1/push/subscriptions`. Langganan terikat ke login yang mendaftarkannya, jadi hilang saat login itu berakhir. Satu login punya satu langganan.

Isi notifikasi, setelah didekripsi:

```json
{ "type": "approval", "id": "0190...", "title": "Izin sudo diminta", "body": "Ada command yang menunggu persetujuan di web-1", "path": "/izin?id=0190...", "expires_at": "2026-12-31T00:10:00Z" }
```

- `type` sama dengan `PushKind`. Percobaan memakai `test`.
- `approval` dipakai untuk dua hal. Untuk permintaan sudo, `path`-nya `/izin?id=ID`. Untuk AI yang meminta akses atau kendali sesi, `path`-nya `/izin`, dan `id`-nya ada di `GET /v1/access-requests`.
- `id` adalah ID permintaan izin, sesi, atau task. `path` adalah halaman di web: `/izin?id=ID`, `/izin`, `/sesi/ID`, `/tugas/ID`, atau `/akun-ai`. Keduanya, dan `expires_at`, bisa kosong atau tidak ada.
- Command dan alasan dari AI tidak pernah ikut, karena notifikasi bisa terlihat di layar terkunci. Notifikasi bukan tempat menyetujui.
- Endpoint harus https dan punya alamat publik. Server push di jaringan lokal hanya diterima saat `APP_ENV=development`.
