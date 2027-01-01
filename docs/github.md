# GitHub untuk semua terminal dan agent

User menghubungkan GitHub satu kali di halaman Koneksi. Setelah itu `git clone`, `pull`, dan `push` lewat `https` langsung jalan di semua server dan komputer, untuk orang maupun agent, tanpa login satu per satu.

## Menghubungkan

1. User menekan "Hubungkan GitHub", dan mengisi nama organisasi kalau repo-nya milik organisasi.
2. GitHub menampilkan app baru yang sudah terisi. User menekan "Create GitHub App".
3. Jentera menyimpan app itu, lalu langsung membuka halaman pilihan repo. User memilih repo dan menekan "Install".

App-nya milik user sendiri, dibuat dengan [GitHub App Manifest](https://docs.github.com/en/apps/sharing-github-apps/registering-a-github-app-from-a-manifest). Tidak ada ID atau kunci yang disalin. Untuk akun pribadi dan organisasi, hubungkan dua kali. Repo ditambah atau dikurangi lewat "Pilih repo", kapan saja.

Hanya pemilik organisasi yang bisa membuat app di organisasi itu. Untuk orang lain, GitHub menampilkan halaman 404.

## Yang dilihat git

Setiap terminal dan command yang dibuka Jentera membawa variabel `GIT_CONFIG_PARAMETERS`. Isinya credential helper untuk `https://github.com`, jadi tidak ada file yang diubah di server.

```
git push -> credential helper -> curl -> ~/.jentera/JENTERA_ID.git.sock -> koneksi SSH -> Jentera -> GitHub
```

- Token dibuat saat git memintanya. Isinya izin untuk satu repo, dan berlaku paling lama satu jam.
- Untuk repo yang tidak dibuka di Jentera, git memakai setelan user di server itu, seperti sebelumnya.
- `git github-token` mencetak token untuk repo di folder itu, dan `git github-token acme/web` untuk repo lain. `gh` memakainya dengan `GH_TOKEN=$(git github-token) gh pr create`.
- Alamat `git@github.com:...` tetap memakai kunci SSH. Agent yang ditolak di sana diberi tahu untuk memakai `https`.
- Terminal yang dibuka di luar Jentera, misalnya lewat SSH biasa, tidak berubah. Terminal yang sudah terbuka sebelum Jentera diperbarui perlu dibuka ulang.

## Siapa boleh repo mana

| Yang memakai git | Repo yang terbuka |
|---|---|
| Terminal yang dibuka orang, dan agent yang dimulai orang | Semua repo yang dibuka orang itu di GitHub |
| Terminal, command, dan agent dari koneksi AI | Hanya repo di izin koneksi itu |

Kalau koneksi AI memakai repo yang belum diizinkan, user mendapat permintaan izin, dan git menunggu jawabannya paling lama 10 menit. Jawaban "Izinkan" menambahkan repo itu ke koneksinya, jadi tidak ditanya lagi. Permintaan yang belum dijawab tetap ada setelah git berhenti menunggu.

App-nya boleh membaca dan mengubah isi repo, workflow, pull request, dan issue, serta membaca hasil check. App-nya tidak boleh mengubah setelan repo, jadi perlindungan branch `main` di GitHub tetap berlaku. Pasang perlindungan itu kalau agent tidak boleh push langsung ke `main`.

## Mencabut

- "Putuskan" di halaman Koneksi mencabut token yang masih berlaku dan pemasangan app di GitHub. Pendaftaran app-nya dihapus user di GitHub, karena hanya user yang bisa.
- Mencabut koneksi AI mencabut token yang didapat koneksi itu. Stop darurat mencabut semua token.
- Token yang dikeluarkan sebelum Jentera dimulai ulang tidak bisa dicabut, dan berakhir sendiri dalam satu jam.

## Batasnya

- Semua terminal di satu server memakai user OS yang sama. Proses di sana bisa memakai socket git atas nama sesi lain yang masih berjalan, seperti pada izin sudo. Untuk pemisahan yang sungguhan, pakai server lain.
- Token bisa dipakai di tempat lain selama masih berlaku. Karena itu token dibatasi ke satu repo.
- Pull request yang dibuat dengan token ini tampil dari bot milik app, bukan dari user. Nama di commit tetap mengikuti `user.name` dan `user.email`.
- Di server harus ada `curl`. Di komputer dengan aplikasi Jentera dibutuhkan versi Agent yang menyediakan socket git.
- Hanya GitHub.com. GitHub Enterprise Server dan penyedia lain belum didukung.
