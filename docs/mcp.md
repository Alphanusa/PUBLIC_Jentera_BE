# MCP untuk aplikasi AI

Jentera punya satu alamat MCP, yaitu `PUBLIC_URL/mcp`. ChatGPT, Claude, Codex, dan Claude Code memakai alamat yang sama. Alamat itu bukan rahasia: aplikasi baru bisa berbuat sesuatu setelah user login ke Jentera dan menyetujui koneksinya.

## Menyambungkan

Tempel alamatnya di pengaturan konektor ChatGPT atau Claude. Untuk Claude Code dan Codex:

```bash
claude mcp add --transport http jentera https://jentera.contoh.id/mcp   # lalu /mcp di dalam Claude Code untuk login
codex mcp add jentera --url https://jentera.contoh.id/mcp
```

Browser membuka Jentera. User memilih server, folder, akun AI, MCP lain dari [pusat MCP](#pusat-mcp), dan kemampuan (`terminal`, `files`, `agent`), lalu menekan Izinkan. User butuh `mcp:manage`.

- Setiap persetujuan membuat satu koneksi dengan izinnya sendiri. Izin dibaca ulang pada setiap permintaan, jadi perubahan di "Atur akses" langsung berlaku.
- Koneksi tidak pernah boleh lebih dari pemiliknya. Kalau pemiliknya kehilangan `mcp:manage`, koneksinya terblokir.
- AI tidak bisa menyetujui sudo, mengubah izin, membaca secret, atau melihat terminal login akun AI, walaupun pemilik koneksinya admin.
- **Batas folder** berlaku untuk tool file dan folder awal terminal, command, agent, dan tugas. Command di terminal tetap bisa membuka folder lain yang boleh dibaca user `jentera` di server itu. Kalau AI harus benar-benar dibatasi, jangan beri `terminal`. Batas "folder project" mengikuti folder project di setiap server, juga setelah diganti.
- **Putuskan** langsung mencabut token dan menjeda tugasnya. Terminal yang sedang berjalan tidak dimatikan.

### Workspace Lokal di aplikasi desktop

Workspace Lokal tidak punya alamat. Aplikasi AI di komputer yang sama menjalankan `Jentera mcp`, yang meneruskan stdio ke aplikasi desktop yang sedang terbuka:

```bash
claude mcp add jentera-lokal -- "C:\Program Files\Jentera\Jentera.exe" mcp
codex mcp add jentera-lokal -- "C:\Program Files\Jentera\Jentera.exe" mcp
```

Tool, izin, antrean tugas, dan halaman persetujuannya sama. Bedanya:

- Tidak ada login dan token. Aplikasi dikenali dari nama yang disebutnya sendiri. Saat aplikasi itu pertama kali memakai sebuah tool, Jentera bertanya, dan user mengizinkannya satu kali. Sebelum itu semua tool menjawab `waiting_for_user`, atau `denied_by_user` selama 15 menit setelah ditolak.
- Program lain yang berjalan dengan akun user yang sama bisa memakai nama aplikasi yang sudah diizinkan, seperti program itu juga bisa membaca token yang disimpan aplikasi AI.
- Antrean berhenti selama aplikasi desktop tertutup.

## Cara AI bekerja

1. `register_controller` mendaftarkan chat dengan sebuah nama, dan nama project kalau ada. Semua tool lain memakai `controller_id` yang dikembalikan. Chat baru menemukan pekerjaan lama lewat `get_work_context`.
2. `list_servers` memperlihatkan server beserta deskripsi tujuannya. Yang belum diizinkan diminta dengan `request_access`, dan user yang menjawab.
3. Terminal yang dibuka AI dikendalikan chat itu. User bisa mengambil alih kapan saja, dan chat lain memintanya dengan `request_handover`.
4. Command root ditulis `jentera-sudo ...`, dan menunggu persetujuan seperti biasa. `sudo` biasa ditolak server, dan [jawabannya memberi saran](#kalau-sudo-ditolak).
5. Sebelum mengubah sesuatu, AI wajib menyebut tujuannya, lewat `purpose` di `register_controller` atau lewat `set_purpose`. Tanpa itu tool menjawab `purpose_required`. Semua tindakan setelahnya, dari command sampai panggilan MCP, dikelompokkan di bawah tujuan itu di halaman Audit. `set_purpose` dengan `step` menandai bagian pekerjaan, misalnya "Bikin navbar". Tujuan berakhir setelah 4 jam tanpa tindakan.
6. `purpose` di tool lain tetap opsional, yaitu alasan singkat untuk satu tindakan.

Yang tidak membutuhkan tujuan: tool yang hanya membaca data Jentera, dan tool yang menghentikan sesuatu (`interrupt_session`, `close_session`, `cancel_command`, `pause_tasks`, `cancel_tasks`). Aplikasi yang tersambung sebelum `set_purpose` ada mungkin perlu disegarkan supaya melihat tool itu.

### Siapa mengerjakan apa

Chat yang tersambung adalah **leader**, dan Codex atau Claude Code yang dimulainya adalah **worker**. Panduan keduanya disimpan di Jentera, di [`core/role`](../core/role), dan sampai sendiri ke semua akun, server, dan komputer. Tidak ada yang dipasang di folder project atau di pengaturan CLI.

| | Leader | Worker |
|---|---|---|
| Tugasnya | Bicara dengan user, merencanakan, membagi, memeriksa | Mengerjakan satu tugas sampai selesai dan dites |
| Menulis dan memperbaiki kode | Tidak, sekecil apa pun, kecuali user memintanya | Ya, di dalam tugas, folder, dan branch-nya |
| Kalau ada yang kurang jelas | Bertanya ke user | Mengakhiri gilirannya dengan satu pertanyaan ke leader |
| Yang dilihatnya | Hanya pesan terakhir worker, lalu hasilnya diperiksa sendiri | Hanya isi tugasnya, bukan chat leader |
| Push, merge, deploy, hapus data | Menyebutnya di tugas | Hanya kalau tugasnya menyebutnya |

- **Leader** mendapat intinya saat tersambung (`instructions`), dan panduan lengkapnya di `your_role` dari `register_controller`. Cara ini juga sampai ke ChatGPT, yang tidak membaca file skill. Koneksi tanpa kemampuan `agent` tidak mendapatkannya, karena tidak punya worker.
- **Chat lama ikut mendapat panduan baru.** Aplikasi menyimpan `instructions` dan daftar tool dari saat chat itu dimulai, jadi perubahan di sana tidak sampai ke chat lama. Karena itu Jentera mencatat versi panduan yang sudah diterima setiap chat. Kalau panduannya berubah, panggilan `set_purpose` atau `register_controller` berikutnya membawa panduan baru itu, satu kali. Leader juga bisa memintanya kapan saja dengan `register_controller` yang hanya berisi `controller_id`.
- **Worker** mendapatnya saat dimulai: Claude Code lewat `--append-system-prompt`, Codex lewat `developer_instructions`, digabung dengan `developer_instructions` milik user kalau ada. Agent yang dimulai user sendiri tidak mendapatkannya.
- **Semua agent yang dimulai lewat Jentera**, juga oleh user sendiri, diberi tahu sejak awal apa yang disiapkan Jentera di server itu: cara memakai root sesuai keadaan sudo-nya (`jentera-sudo`, `jentera-admin` di komputer, atau tidak bisa), git ke GitHub yang sudah login, dan folder project.
- Ini petunjuk, bukan pagar: leader dengan kemampuan `terminal` atau `files` tetap bisa menulis file. Jentera tidak mencegahnya, karena leader butuh kemampuan yang sama untuk memeriksa hasil worker-nya.

### Referensi project

Di halaman Project, user bisa mencatat tautan dokumen dan repo milik project itu, paling banyak 20. Jentera memberikannya sendiri, jadi tidak perlu ditulis ulang di chat atau di setiap tugas:

- **Leader** menerimanya di `project_references` dari `register_controller` dan `get_controller`.
- **Worker** menerimanya saat dimulai atau dilanjutkan, bersama panduannya. Worker yang sedang berjalan tetap memakai daftar lama.

Yang masuk konteks hanya nama dan tautannya. Worker membuka isinya saat tugasnya membutuhkan, dengan akses yang sudah ia punya: repo GitHub lewat [git yang sudah login](github.md), halaman web kalau bisa dibuka tanpa login. Jentera tidak mengambil isinya, dan referensi tidak menambah izin apa pun.

Hanya user dengan `session:control` yang bisa mengubahnya, bukan AI, karena semua worker di project itu membacanya. Project dikenali dari aplikasi dan namanya, jadi project "Toko" di ChatGPT dan di Claude punya daftar sendiri-sendiri. Chat tanpa project tidak punya referensi.

Yang lain sudah punya tempat sendiri: cara kerja di [skill](#skill), aturan repo di `CLAUDE.md` atau `AGENTS.md`, dan catatan hasil kerja di [folder project](#tempat-ai-menaruh-pekerjaannya).

### Skill

Skill adalah panduan milik user untuk satu jenis pekerjaan, misalnya cara menulis kode atau pesan commit, boleh dengan script dan file referensi. User menyimpannya sekali di halaman Skill, lalu semua worker di semua akun, server, dan komputer bisa memakainya. Rancangannya ada di [`core/skill`](../core/skill).

Supaya konteks tidak habis, tidak ada yang mendapat semuanya:

| | Yang selalu masuk konteks | Isi lengkapnya |
|---|---|---|
| Worker | Nama dan satu kalimat, hanya untuk skill yang dipilih leader bagi tugas itu dan skill "Selalu dipakai" | Dibaca worker dari file. "Selalu dipakai" dibaca sebelum mulai, yang lain saat pekerjaannya sampai di sana |
| Leader | Nama dan satu kalimat, hanya untuk skill yang ditandai untuk leader | Dibaca lewat `get_skills` saat dibutuhkan |

- **Bawaannya untuk worker saja.** Leader melihat nama, kegunaan, dan kebutuhan skill worker saat memilih, dengan `get_skills`, lalu menyebutnya di `skills` pada `start_agent` atau di setiap tugas `create_tasks`.
- **Leader dan worker boleh mengusulkan skill**, dan usulannya baru berlaku setelah user menyetujuinya di halaman Skill. Alasannya, semua worker berikutnya mengikuti isinya dan menjalankan scriptnya, sedangkan AI bisa terpengaruh tulisan dari web atau repo. Halaman itu menyebut siapa yang mengusulkan: leader, atau worker beserta sesi dan tugasnya.
  - Leader memakai `save_skill`.
  - Worker menulis folder `~/.jentera/runs/ID/new-skills/NAMA`, berisi `SKILL.md` dengan `description`, `compatibility`, dan `reason` di bagian atasnya, ditambah script kalau perlu. Jentera mengambilnya saat gilirannya selesai, paling banyak 3 skill per giliran. Hasilnya, termasuk alasan kalau ditolak, ditulis di awal laporan worker itu, supaya leader membacanya.
  - Worker diminta mengusulkan hanya kalau tugasnya meminta, atau kalau caranya sulit ditemukan dan jelas akan dipakai lagi. Worker tahu nama skill lain yang ada. Skill yang tidak diterimanya tidak bisa diubahnya, dan usulan lain yang masih menunggu tidak bisa ditimpanya.
  - Worker di komputer Windows belum bisa mengusulkan, karena Jentera belum tahu kapan gilirannya selesai di sana.
- **Skill yang dinonaktifkan** tetap tersimpan, tetapi tidak terlihat oleh leader maupun worker, dan perubahannya tidak bisa diusulkan.
- **Skill adalah folder**: `SKILL.md` paling besar 64 KB, ditambah paling banyak 200 file lain, semuanya paling besar 2 MB. Di server, salinannya ada di `~/.jentera/runs/ID/skills/NAMA`, satu untuk setiap agent, dan dihapus setelah 30 hari. Jadi perubahan skill berlaku untuk agent berikutnya.
- **Script** dijalankan worker sebagai user biasa di server itu, dengan batas yang sama seperti command lain dari worker. Root tetap lewat persetujuan. Leader tidak menjalankan script. Yang harus ada di server, misalnya Python atau Linux, ditulis di kebutuhan skill, supaya leader tidak memilihnya untuk server yang tidak cocok. Jentera tidak memeriksanya dan tidak memasang apa pun.
- Yang tidak ikut dari sebuah plugin: hook, command, dan MCP-nya.
- Agent yang dimulai user sendiri tidak mendapat skill dari Jentera.

### Supaya chat yang memimpin hemat token

Setiap jawaban tool tetap tinggal di chat yang memimpin, dan ikut dibaca lagi pada setiap pesan berikutnya. Karena itu jawaban bawaannya pendek, dan isi lengkapnya hanya dikirim kalau diminta dengan `full: true`.

| Tool | Bawaan | Dengan `full: true` |
|---|---|---|
| `read_output`, `wait_for_session` di terminal biasa | 4 KB terakhir | Semua sejak `cursor`, 40 KB per panggilan |
| `read_output`, `wait_for_session` di sesi Codex dan Claude Code | Keadaan dan jawaban terakhirnya, tanpa isi terminal. Layarnya ikut kalau agent bertanya, gagal, kena limit, atau keadaannya tidak diketahui | Sama seperti terminal biasa |
| `get_agent_status` | Selama agent bekerja hanya keadaannya. Setelah itu 4.000 karakter pertama jawabannya | 20.000 karakter |
| `exec_command`, `get_command` | 4 KB terakhir stdout dan stderr masing-masing | 20 KB masing-masing |
| `get_task` | Instruksi dan jawaban yang panjang dipotong | Semua |

- `truncated: true`, atau `…` di akhir teks, berarti ada yang tidak ikut dikirim.
- `screen: true` memperlihatkan layar terminal saat itu, juga selama agent bekerja.
- `read_file` membaca 16 KB per panggilan kalau `limit` tidak disebut. `list_directory` memperlihatkan paling banyak 500 isi folder.
- `wait_for_tasks` yang tidak menemukan perubahan hanya mengembalikan status dan `revision`.
- `get_work_context` dan `list_projects` hanya memuat awal ringkasan chat lain. `get_controller` dengan `controller_id` chat itu memuat semuanya.
- Jentera menyuruh AI memanggil `wait_for_work` satu kali setelah memulai pekerjaan, lalu mengakhiri gilirannya kalau belum ada yang siap. Lihat [Chat yang lanjut sendiri](#chat-yang-lanjut-sendiri).

Definisi semua tool dan petunjuk server sekitar 8.500 token, dan dimuat aplikasi satu kali per chat. Aplikasi yang sudah tersambung perlu disegarkan supaya mengenal `full`.

### Kalau GitHub ditolak

Git lewat `https` sudah login di semua terminal dan command, untuk repo yang dibuka user ([panduannya](github.md)). Kalau keluaran command atau terminal memperlihatkan bahwa `git@github.com` atau `gh` belum login, jawaban tool berisi `github_advice`, dan hook agent memberi saran yang sama. Isinya: pakai alamat `https`, dan tulis `GH_TOKEN=$(git github-token) gh ...`.

### Kalau sudo ditolak

Jentera tidak mengalihkan `sudo` ke `jentera-sudo`, jadi persetujuan tidak pernah terlewati. Kalau keluaran command atau terminal memperlihatkan bahwa `sudo` ditolak atau meminta password, jawaban tool berisi `sudo_advice`. `get_server` selalu menyebutnya. Isinya mengikuti keadaan server:

| Keadaan | Saran untuk AI |
|---|---|
| Sudo aktif | Tulis `jentera-sudo COMMAND`, lalu tunggu persetujuan paling lama 10 menit. `-t` hanya untuk program yang harus dijawab user di terminal |
| Sudo off | Kerjakan tanpa root, atau beri user langkah untuk mengaktifkannya |
| Sudo ditahan | Sampaikan alasannya, dan langkah pasang ulang |
| Komputer dengan aplikasi Jentera | Tulis `jentera-admin COMMAND`, yang bertanya di layar komputer itu |

Untuk mengaktifkan sudo yang off:

1. Buka halaman server di Jentera. Di bagian Jentera Agent, tekan **Pasang ulang** (atau **Perbarui**), lalu **Buat perintah baru**.
2. Jalankan perintahnya di tempat yang disebut halaman itu.
3. Jawab `y` pada "Aktifkan sudo lewat persetujuan?". Enter saja berarti tidak.
4. Tekan **Cek ulang** di halaman server. AI juga bisa melakukannya dengan `test_connection`.

Codex dan Claude Code yang dijalankan Jentera di server Linux menerima saran yang sama lewat hook, tepat setelah command-nya ditolak. Sarannya mengikuti keadaan server saat agent itu dimulai.

### Batas pekerjaan berat

Beberapa build atau tes penuh sekaligus bisa menghabiskan CPU dan memori satu server. Di halaman server, tombol Ubah, user mengisi **Batas pekerjaan berat**: berapa yang boleh berjalan bersamaan, 1 sampai 20, dihitung dari semua project, koneksi, dan agent. Sisanya antre, yang datang lebih dulu jalan lebih dulu. Bawaannya kosong, yaitu tanpa batas.

| Yang menjalankan | Kapan ikut antre |
|---|---|
| `check_command` tugas | Selalu. Selama antre statusnya `checking` dengan `waiting_for` berisi `heavy` |
| Leader, lewat `exec_command` | Kalau ia menyebut `heavy: true`. Selama antre statusnya `queued` |
| Worker, dan agent lain yang dimulai lewat Jentera | Kalau ia menulis `~/.jentera/heavy` di depan command-nya. Agent diberi tahu saat dimulai |
| Orang di terminal Jentera | Kalau ia menulis `~/.jentera/heavy` di depan command-nya |

- Waktu antre tidak mengurangi `timeout_seconds` atau batas 30 menit `check_command`. Untuk worker, waktu antre ikut terhitung di `max_minutes` tugasnya.
- Batas yang diganti langsung berlaku, juga untuk yang sedang antre. Yang sudah berjalan tidak dihentikan.
- Giliran lepas sendiri saat command-nya berakhir, mati, atau koneksinya putus. Yang masih jalan di latar belakang setelah command-nya selesai tidak dihitung.
- Kalau Jentera dimulai ulang, pemeriksaan tugas yang masih antre mengantre lagi.
- Ini petunjuk untuk worker, bukan pagar: Jentera tidak mengenali build yang dijalankan tanpa `~/.jentera/heavy`.
- Claude Code dengan aturan izin per command, misalnya `Bash(npm run build)`, akan bertanya lagi, karena command-nya sekarang diawali `~/.jentera/heavy`. Tambahkan aturan `Bash(~/.jentera/heavy npm run build)`.
- Server butuh program `flock` dari paket `util-linux`, yang sudah ada di hampir semua Linux. Komputer Windows belum bisa.
- Kalau satu server dipakai beberapa Jentera, semuanya memakai antrean yang sama, masing-masing dengan batasnya sendiri.

Cara kerjanya ada di [`core/server/heavy.sh`](../core/server/heavy.sh): setiap giliran adalah kunci file di `~/.jentera/heavy.d`.

### Tempat AI menaruh pekerjaannya

Setiap server dan komputer punya satu **folder project**, bawaannya `~/projects`. Untuk server, foldernya diatur di halaman server itu. Untuk komputer, di aplikasi Jentera di komputer itu.

| Isi | Tempat |
|---|---|
| Repo | `<folder project>/<project>/<nama repo>` |
| Catatan | `<folder project>/<project>/catatan`, di luar repo |
| Docker compose | Di dalam repo-nya. Tanpa repo: `<folder project>/<project>/<layanan>` |
| Chat tanpa project | `<folder project>/_tanpa-project/<tanggal>-<nama chat>` |

- Kalau AI tidak menyebut `working_directory`, Jentera membuat folder chat itu dan memulai di sana. `list_servers` menyebut `project_folder`, dan `register_controller` menyebut `work_folder` di dalamnya.
- Sisanya petunjuk, bukan pagar: Jentera mengirimnya ke AI saat tersambung, dan AI tetap bisa membuka folder lain lewat terminal.
- Nama folder dibuat dari nama project yang disebut AI, dengan huruf kecil dan tanda hubung. Nama yang dikoreksi user di Jentera tidak memindahkan folder.
- Chat tanpa project yang menjadi serius mendaftar lagi dengan `controller_id` dan `project_name`. Setelah itu `work_folder`-nya menunjuk ke folder project, dan AI memindahkan isinya.
- Jentera tidak pernah menghapus atau memindahkan folder, juga saat folder project-nya diganti.

Tool yang membuat sesuatu punya `idempotency_key`: panggilan ulang dengan kunci yang sama mengembalikan hasil pertama.

## Tool

| Untuk | Tool |
|---|---|
| Chat dan project | `register_controller`, `set_purpose`, `get_controller`, `list_projects`, `get_work_context` |
| Akses | `request_access`, `get_access_request` |
| Server | `list_servers`, `get_server`, `test_connection` |
| Terminal | `open_session`, `list_sessions`, `get_session`, `read_output`, `wait_for_session`, `send_input`, `send_keys`, `resize_terminal`, `interrupt_session`, `close_session`, `get_session_owner`, `request_handover` |
| Command | `exec_command`, `get_command`, `cancel_command` |
| File | `list_directory`, `stat_file`, `read_file`, `download_file`, `write_file`, `upload_file`, `mkdir`, `rename_file`, `delete_file` |
| Agent | `list_ai_accounts`, `list_models`, `request_login`, `start_agent`, `get_agent_status`, `send_agent_prompt` |
| Pusat MCP | `list_mcps`, `get_mcp_tools`, `use_mcp_tool` |
| Skill | `get_skills`, `save_skill` |
| Tugas | `create_tasks`, `list_tasks`, `get_task`, `wait_for_tasks`, `record_task_update`, `retry_task`, `pause_tasks`, `cancel_tasks` |
| Kabar pekerjaan | `wait_for_work` |
| Catatan | `list_approvals`, `get_approval`, `get_audit_events` |

## Akun Codex dan Claude Code

- Jentera hanya menjalankan CLI resmi. Login disimpan CLI itu di server, dalam satu folder per akun. Jentera menyimpan nama, email, status, dan pemakaian, bukan token atau API key.
- Login yang sudah ada di mesin muncul sebagai akun **"Bawaan"**. Jentera memakainya tanpa mengubah login atau pengaturannya, dan hanya pemilik server itu yang boleh memakainya. Di komputer dengan aplikasi Jentera, login itu dan profil lain yang dibuat di sana baru muncul setelah diizinkan pemiliknya, di halaman Komputer ini.
- AI yang memimpin memilih akun dan modelnya sendiri. Jentera memberi data (sesi yang berjalan, sisa limit, urutan prioritas server itu), dan menolak pilihan di luar izin. Jentera tidak pernah memilihkan atau mengganti akun.
- Setiap akun bisa diberi **catatan pemakaian**, misalnya "jangan sering dipakai". AI yang memimpin membacanya sebagai `note_of_user`, bersama urutan prioritas dan sisa limit.
- Akun dengan **"tanya dulu sebelum dipakai"** (`ask_first`) hanya bisa dipakai AI setelah user mengizinkan, setiap kali. `start_agent` yang pertama menjawab `approval_needed` dan membuat permintaannya. Setelah user mengizinkan, panggilan berikutnya dengan akun, server, dan folder yang sama dijalankan. Izin itu untuk satu sesi, dan hangus setelah 24 jam. Sesi yang dimulai user sendiri tidak ditanya.
- Jentera memulai agent dengan aturan izin bawaan CLI atau pengaturan milik user di server itu, dan tidak pernah menjawab pertanyaannya otomatis. Pertanyaan yang muncul, termasuk "percaya folder ini?" saat akun itu pertama kali memakai sebuah folder, membuat statusnya `waiting_input`. AI yang memimpin atau user menjawabnya di terminal agent.
- Akun yang loginnya habis diminta dengan `request_login`. AI hanya mendapat link ke halaman Jentera, dan user yang login di sana.

## Pusat MCP

MCP dari luar, misalnya Penpot, didaftarkan dan di-login sekali di halaman Koneksi. Setelah itu leader dan agent memakainya lewat Jentera, tanpa memegang kuncinya. Rancangannya ada di `core/mcphub`.

```text
Leader (ChatGPT, Claude)   -> /mcp                (use_mcp_tool)  \
                                                                   Jentera: izin, catatan, kunci -> Penpot, dan lainnya
Agent (Codex, Claude Code) -> /v1/agent-mcp/{id}  (langsung)      /
```

- **Mendaftarkan.** Alamatnya `https`, dengan Streamable HTTP atau SSE. Cara masuknya tanpa kunci, kunci di alamat (`?userToken=...`), kunci di header, atau login lewat browser (OAuth). Semua kunci dan token disimpan terenkripsi dengan `SECRET_KEY`, dan tidak pernah dikirim ke AI, web, log, atau audit. Alamat loopback dan link-local ditolak, dan redirect tidak diikuti.
- **Memberikan ke agent.** Leader menyebut `mcps` di `start_agent` atau di setiap tugas `create_tasks`, hanya dari yang boleh dipakai koneksinya. Agent mendapat token untuk satu sesi, yang hanya membuka MCP itu dan mati bersama sesinya. Panggilan agent tidak lewat percakapan leader, jadi tidak memakan token leader.
- **Aturan per tool.** "Langsung boleh" (bawaan untuk tool yang menyatakan hanya membaca), "Tanya dulu" (bawaan untuk yang lain), atau "Mati". Panggilan yang perlu ditanyakan muncul di halaman Izin dengan isi lengkapnya. Yang dijalankan adalah isi yang dilihat user. User juga bisa mengizinkan sebuah tool untuk satu chat: leader di chat itu dan semua agent-nya lalu memakainya tanpa ditanya, dengan isi apa pun. Aturan untuk semua chat hanya diubah di halaman MCP-nya, dan perubahan di sana mengakhiri izin per chat. Agent menunggu sampai 55 menit; leader mendapat `request_id`.
- **Langkah.** Setiap tool yang dilihat agent punya isian wajib `jentera_step`, yaitu nama langkah untuk catatan. Isian itu tidak diteruskan ke MCP-nya.
- **Titik balik.** Untuk Penpot, Jentera menyimpan versi file sebelum perubahan pertama di setiap tujuan. Kalau gagal, perubahannya ditahan. Dengan MCP Penpot resmi, filenya harus terbuka di browser dengan plugin yang tersambung.
- **Muter-muter.** Jentera menjeda AI dan bertanya kepada user kalau 12 panggilan terakhir hanya berisi satu atau dua panggilan yang sama, 10 panggilan berturut-turut gagal, atau batas panggilan yang diatur user tercapai. Setelah satu jam di langkah yang sama, user hanya diberi tahu.
- **Konektor akun.** Di sesi yang dimulai AI, konektor claude.ai dan app ChatGPT dari akunnya tidak dimuat. MCP di konfigurasi CLI server itu tetap dimuat.

Belum bisa: MCP stdio, resource dan prompt dari MCP, agent di PC Windows, dan agent di workspace Lokal (server tidak punya alamat ke komputer itu). Leader di workspace Lokal bisa memakai MCP yang tidak butuh login lewat browser.

## Tugas

`create_tasks` membuat satu daftar. Setiap tugas dikerjakan agent baru, dan mulai setelah semua tugas di `depends_on` selesai.

| Agent selesai, lalu | Status | Tugas yang menunggunya |
|---|---|---|
| `check_command` berhasil | `done` | Mulai sendiri |
| `check_command` gagal | `failed` | Tetap menunggu |
| tidak ada `check_command` | `review` | Menunggu `record_task_update` dari AI, atau jawaban user |

- Antrean berjalan terus walaupun chat pembuatnya sudah ditutup.
- Izin koneksi, server, folder, akun, dan model dicek lagi saat setiap tugas mulai.
- Terminal tugas ditutup setelah agent selesai, supaya akunnya bebas. Selama user memegang kendali terminalnya, tugas menunggu.
- AI boleh mengulangi tugas paling banyak dua kali. Dengan akun yang sama, agent melanjutkan percakapannya dan diberi tahu output pemeriksaan yang gagal.
- Tugas dengan akun `ask_first` meminta izin user begitu tugas sebelumnya selesai, dan menunggu dengan `waiting_for` berisi `approval`. Izinnya berlaku untuk tugas itu. Kalau ditolak, tugasnya gagal. Kalau AI mengulangi tugas itu, user ditanya lagi; kalau user yang mengulanginya, itu sudah berarti izin.
- Akun cadangan hanya dipakai kalau akun utamanya penuh saat tugas akan mulai, bukan karena limit.
- Kalau login habis di tengah tugas, tugas itu menunggu dan dilanjutkan dengan percakapan yang sama setelah user login lagi.
- Stop darurat dan pemutusan koneksi menjeda daftar. Hanya user yang bisa melanjutkannya.
- **Hasil kerja.** Worker diminta menutup laporannya dengan daftar commit, link PR, file yang dibutuhkan orang lain, dan hasil tes. Jentera menyimpannya sebagai `results`, terpisah dari ringkasan:
  - Agent di tugas berikutnya menerima `results` dari tugas di `depends_on`, beserta server, folder, dan branch-nya. Percobaan ulang dengan akun lain menerima `results` percobaan sebelumnya.
  - AI yang memimpin, juga dari chat lain di project yang sama, membacanya di `get_task`, `get_agent_status`, `list_tasks`, dan `get_work_context`. Worker dari `start_agent` tidak menerimanya sendiri, jadi leader menuliskannya di prompt.
  - Isinya menurut worker sendiri, dan filenya tetap di server. Jentera tidak memeriksa atau menyalinnya. Kalau worker lupa menulis daftarnya, `results` kosong.
  - Giliran yang tidak menulis daftar tidak menghapus daftar sebelumnya. Di komputer Windows `results` selalu kosong, karena Jentera belum bisa membaca laporan agent di sana.
- Jentera tidak membuat git worktree. AI yang memimpin membuatnya dulu dengan `exec_command` untuk tugas yang mengubah kode bersamaan.

## Chat yang lanjut sendiri

Chat ChatGPT atau Claude tidak perlu ditanya "sudah selesai belum?". Saat pekerjaan yang dimulainya siap, Jentera mencatat satu **kabar** untuk chat itu, dan aplikasinya melanjutkan chat yang sama. Rancangannya ada di `core/wake` dan `core/mcp/wake.go`.

Yang menjadi kabar:

- agent dari `start_agent` selesai bekerja, gagal, bertanya, kena limit, atau login-nya habis;
- tugas gagal, menunggu diperiksa (`review`), menunggu jawaban, atau menunggu login;
- satu daftar tugas selesai semuanya.

| Aplikasi | Cara chat-nya tahu |
|---|---|
| ChatGPT | **MCP Events.** Chat berlangganan event `work.ready`. Jentera mengirim webhook ke alamat yang diberikan ChatGPT, lalu ChatGPT menjalankan chat itu. Karena itu tidak selalu terjadi, chat-nya juga menjadwalkan satu pengecekan |
| Claude Code, dan aplikasi lain dengan **MCP Tasks** | Panggilan `wait_for_work` menjadi task di latar belakang. Aplikasinya bertanya sendiri setiap 10 detik, dan melanjutkan chat saat ada kabar |
| Aplikasi lain | `wait_for_work` menunggu paling lama 20 detik, lalu menyuruh AI mengakhiri gilirannya. Setelah itu user mendapat notifikasi, dan `wait_for_work` berikutnya mengembalikan kabar yang terlewat |

- Kabar lama tentang tugas atau agent yang sama diganti yang baru, dan kabar yang sudah tidak berlaku tidak diberikan. Kabar dan riwayatnya dihapus setelah 30 hari.
- Notifikasi ke HP tetap dikirim, supaya user tahu walaupun aplikasinya tidak melanjutkan chat.
- Stop darurat menahan semua kabar sampai user melanjutkan AI. Memutuskan koneksi menghapus langganannya.

### Supaya kabar tidak hilang

| Yang bisa terjadi | Yang dilakukan Jentera |
|---|---|
| Jentera atau databasenya berhenti tepat saat agent selesai | Setiap 5 menit, dan saat mulai, mencocokkan keadaan agent dan tugas selama 24 jam terakhir dengan kabarnya, lalu membuat yang belum ada |
| Aplikasi chat tidak bisa dihubungi | Mengirim ulang selama sekitar satu hari. Kalau aplikasinya memperpanjang langganan, kiriman yang gagal langsung dicoba lagi |
| Aplikasi menerima kiriman, tetapi chat-nya tidak berbuat apa-apa | Mengirim sekali lagi setelah 15 menit, dengan ID event baru |
| Jawaban `wait_for_work` hilang di jalan | `wait_for_work` berikutnya memberikan kabar yang sama sekali lagi, dengan `told_before: true`, kecuali chat itu sudah memakai tool lain setelahnya |
| Chat baru berlangganan setelah kabarnya ada | Langsung mengirim kabar yang masih menunggu |
| Aplikasi menerima kiriman, tetapi tidak membangunkan chat-nya | `wait_for_work` sudah menyuruh chat itu menjadwalkan satu pengecekan sebelum pergi, lihat [di bawah](#pengecekan-terjadwal) |
| Semua itu tidak berhasil | Memberi tahu pemilik koneksi lewat notifikasi, paling sering satu kali per jam untuk setiap chat |

Halaman Koneksi memperlihatkan riwayat setiap kabar: kapan dikirim, gagal, diambil, atau dipindah.

### Chat lain yang melanjutkan

Kabar mengikuti chat yang memimpin pekerjaannya sekarang, bukan chat yang memulainya.

- `request_handover` dengan `session_id` memindahkan satu terminal beserta kabar agent-nya, juga ke chat dari koneksi lain setelah user setuju.
- `request_handover` dengan `from_controller_id` memindahkan semua pekerjaan chat sebelumnya di koneksi yang sama: terminal, agent, daftar tugas, dan kabar yang belum sampai. User yang sedang memegang kendali sebuah terminal tetap memegangnya.
- Daftar tugas tidak bisa pindah ke koneksi lain, karena izinnya mengikuti koneksi yang membuatnya.

### Menyalakannya di ChatGPT

1. Buka pengaturan konektor Jentera di ChatGPT, lalu segarkan daftar tool-nya. Aplikasi yang tersambung sebelum fitur ini ada belum tahu event-nya.
2. Di chat yang memimpin, minta ChatGPT berlangganan event `work.ready` dari Jentera untuk chat itu, lalu setujui. Lakukan sebelum pekerjaan dimulai. Jentera juga menyuruh AI menawarkannya satu kali per chat.
3. Beri pekerjaannya, lalu tinggalkan chat itu.

#### Pengecekan terjadwal

Event saja belum bisa diandalkan: ChatGPT bisa menerima kabarnya tanpa menjalankan chat. Karena itu, kalau belum ada yang siap, `wait_for_work` menyuruh chat membuat **satu** tugas terjadwal sebelum mengakhiri gilirannya. Langganan tidak diperlukan untuk ini.

- Tugasnya berjalan satu kali, di chat yang sama, pada perkiraan waktu pekerjaannya selesai, paling cepat 15 menit lagi.
- Isinya memanggil `wait_for_work` dengan `controller_id` chat itu, lalu melanjutkan pekerjaannya.
- Kalau saat itu belum ada yang siap, pengecekan berikutnya dijadwalkan dua kali lebih jauh. Jadi limit chat tidak habis untuk bertanya terus.

Ini berupa petunjuk untuk AI, bukan sesuatu yang bisa dipaksakan Jentera. Aplikasi tanpa tugas terjadwal mengabaikannya, dan user tetap mendapat notifikasi.

#### Kalau ChatGPT menjeda langganannya sendiri

Langganan di ChatGPT adalah sebuah tugas di halaman **Scheduled**. Status `is_enabled` dan `paused` adalah milik tugas itu. Jentera tidak bisa membaca atau mengubahnya: protokolnya tidak punya pesan untuk menjeda, dan ChatGPT tidak mendukung pesan `terminated`. [Menurut OpenAI](https://help.openai.com/en/articles/10291617), tugas bisa dijeda kalau tidak aktif, menunggu persetujuan, atau chat-nya diarsipkan atau dihapus. Ada laporan bahwa tugasnya dijeda 4 detik setelah kiriman diterima, tanpa riwayat run, di [server MCP lain](https://community.openai.com/t/mcp-events-dot-task-pauses-4-seconds-after-http-200-with-no-visible-run/1453061).

Untuk tahu apa yang terjadi, cocokkan jam jeda di ChatGPT dengan:

1. **Koneksi > Riwayat kabar** di Jentera: jam kabar dikirim, dan apakah ChatGPT menerimanya.
2. Log server Jentera:

| Baris di log | Artinya |
|---|---|
| `An app subscribed a chat` | ChatGPT berlangganan, atau memperpanjang (`renewed=true`) |
| `An app ended the subscription of a chat` | ChatGPT yang menghentikan langganannya |
| `A request of an app was refused` dengan `method=events/subscribe` | Jentera menolak langganan atau perpanjangannya, dengan sebabnya |
| `An app did not take a notice` | ChatGPT menolak kiriman |

Pada pemakaian nyata pertama, 2 Januari 2027, langganannya tiga kali berhenti setelah tepat satu kabar diterima ChatGPT. Pada percobaan keempat, log Jentera memperlihatkan ChatGPT menghentikan langganannya sendiri sekitar 5 detik setelah kabar dikirim, dan menurut ChatGPT chat-nya tidak terbangun. Penyebabnya ada di sisi ChatGPT dan belum diketahui.

Karena itu `wait_for_work` memberi tahu chat kalau langganannya mati, menyuruhnya menyalakan lagi sebelum mengakhiri giliran, dan menyuruhnya menjadwalkan satu pengecekan.

Kabar yang muncul selama langganan berhenti tidak hilang: Jentera mengirimnya saat chat berlangganan lagi, dan `wait_for_work` juga memberikannya.

Jentera harus bisa dibuka dari internet, dan server Jentera harus bisa mengirim HTTPS ke internet. Workspace Lokal tidak punya alamat, jadi di sana event tidak tersedia.

### Menyalakannya di Claude

Claude Code 2.1.304 atau yang lebih baru memakai MCP Tasks tanpa pengaturan. Minta ia memanggil `wait_for_work` setelah memulai pekerjaan. Program Claude Code harus tetap terbuka, karena programnya yang bertanya ke Jentera.

### Webhook

- Alamatnya harus `https` di internet. Alamat di jaringan sendiri ditolak dan redirect tidak diikuti, jadi langganan tidak bisa dipakai untuk membuka layanan di dalam jaringan.
- Alamat baru harus menjawab sebuah tantangan dulu. Perpanjangan tidak ditantang lagi, juga kalau secret-nya diganti, karena perpanjangan yang gagal mematikan langganan di aplikasinya. Setelah secret diganti, yang lama ikut menandatangani selama 10 menit.
- Kabar yang sudah menunggu saat chat berlangganan dikirim 5 detik kemudian, supaya aplikasinya menerima jawaban langganannya lebih dulu.
- Isinya hanya jenis, judul, status, dan ID. Hasil pekerjaan dibaca chat itu sendiri dengan izin koneksinya. Tanda tangannya mengikuti Standard Webhooks, dan secret-nya disimpan terenkripsi dengan `SECRET_KEY`.
- Kiriman yang gagal diulang dengan ID event yang sama setelah 5 detik, 30 detik, 2 menit, 10 menit, 1 jam, 3 jam, 8 jam, dan 12 jam. Setelah kegagalan kelima, yaitu sekitar 13 menit, user diberi tahu. Sesudah yang terakhir, kabarnya tetap menunggu di `wait_for_work`.
- Langganan berlaku 24 jam kalau aplikasinya tidak meminta waktu lain, paling lama 30 hari, atau tanpa batas kalau diminta begitu. Aplikasi memperpanjangnya sendiri.

## Login koneksi

Jentera adalah server OAuth-nya sendiri: authorization code dengan PKCE S256, Client ID Metadata Document, dan dynamic client registration sebagai cadangan. Access token berlaku satu jam dan hanya untuk `/mcp`. Refresh token diganti setiap dipakai, dan pemakaian ulang token lama mencabut semua token koneksi itu. Database hanya menyimpan hash-nya.

## Yang sudah dan belum dicoba

Codex 0.180.0 dan Claude Code 2.1.358 yang asli sudah login ke `/mcp` dan membaca daftar tool-nya, dengan dynamic client registration. Keduanya juga sudah menjalankan daftar tugas lewat Jentera di server tiruan, dengan API key dan model tiruan: status, pertanyaan "percaya folder ini?", limit, login yang ditolak, dan pemakaian token terbaca. Yang belum:

- Client ID Metadata Document sungguhan, yaitu cara utama Codex dan Claude Code. Server Jentera harus bisa membuka `https://chatgpt.com` dan `https://claude.ai` untuk membaca dokumen itu.
- Koneksi dari ChatGPT dan Claude di web, karena butuh alamat yang terbuka di internet.
- Chat yang lanjut sendiri di ChatGPT dan Claude Code sungguhan. ChatGPT sungguhan sudah bisa berlangganan, tetapi tugasnya dijeda beberapa menit kemudian (lihat di atas). Protokolnya diuji dengan aplikasi tiruan yang mengirim pesan yang sama. Kiriman yang diterima ChatGPT belum berarti jawabannya muncul di chat: ada laporan bahwa jawaban itu tidak tampil di chat asalnya ([openai/codex#70218](https://github.com/openai/codex/issues/70218)).
- Akun langganan sungguhan. Alur login lewat link dan sisa limit langganan hanya diuji dengan CLI tiruan, yang dicocokkan dengan CLI asli tanpa akun.
- Agent di PC Windows. Di sana Jentera tidak tahu apa yang sedang dikerjakan agent, jadi tugas baru dianggap selesai setelah programnya berakhir.
