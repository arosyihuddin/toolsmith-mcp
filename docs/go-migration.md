# Go migration and parity notes

Status: **Go is the only backend implementation in this branch.** The retired
Bun/TypeScript server source, CLI, tests and backend dependencies have been
removed. `src/ui/` remains as the internal SvelteKit SPA and is built separately
to `dist/ui/`. The Go server is the only backend runtime; the `eval` tool uses
a bundled Bun child process for JavaScript (never Node). Release archives bundle
Bun 1.4.0, ast-grep 0.51.4, and GitHub CLI 2.108.0 for Linux, Windows and
macOS; Android installs Bun and `gh` from Termux packages. Android/Termux uses
`termux-services`/runit for the Go server when available; the installer attempts
`pkg install termux-services` and registers `$PREFIX/var/service/toolsmith`.
If package installation fails, binary installation still succeeds with explicit
manual-start instructions; the service scripts remain in place so they can be
enabled after installing the package later. ast-grep is attempted through Termux package
repositories and is unavailable if no package is offered.

The Go backend registers 72 native tools and includes the MCP HTTP handler,
control-plane, terminal PTY, Server Mode and Go CLI/release packaging. This does
not mean every historical TypeScript behavior has full parity; the remaining
gaps are listed below. Production services, production databases and user data
must not be modified as part of local migration validation.

## Struktur dan build saat ini

- Backend Go: `backend-go/` (`cmd/toolsmith` and `internal/*`).
- Internal UI: `src/ui/`, built by Vite + SvelteKit `adapter-static` to
  `dist/ui/`, with fallback `200.html`.
- Runtime binary: `dist/toolsmith-go`; it serves the static UI and delegates
  JavaScript `eval` to the adjacent Bun runtime shipped in release archives.
- `package.json` and `bun.lock` contain only the dependencies and scripts needed
  to build/check the internal UI. They are not backend package manifests.

Commands:

- `make build-ui` — build only the internal static SPA.
- `make build-go` — build the Go backend to `dist/toolsmith-go`.
- `make build-migration` — build UI and Go backend.
- `cd backend-go && go test ./... && go vet ./...` — validate Go code.
- `make package-go-release VERSION=x.y.z COMMIT=<sha>` — create local Go release
  archives; this does not publish or deploy them.

## Rencana fase 0–4

### Fase 0 — fondasi server dan build

**Tujuan:** menyiapkan kerangka Go yang dapat dikembangkan dan dibangun berdampingan
dengan runtime lama, tanpa cutover.

Checklist:

- [x] Buat module `backend-go/go.mod` tanpa dependency eksternal untuk fondasi.
- [x] Buat entrypoint HTTP server standard library dan graceful shutdown.
- [x] Tambahkan `GET /health`.
- [x] Sajikan static file dari `dist/ui/`.
- [x] SPA fallback memprioritaskan `index.html`, dengan kompatibilitas `200.html`
      untuk output adapter-static saat ini.
- [x] Tambahkan unit test health, static asset, dan fallback SPA.
- [x] Tambahkan target Makefile untuk build UI, build Go, dan build keduanya.
- [x] Tambahkan script build Go dan pisahkan build UI static.
- [x] Dokumentasikan peta modul, fase, risiko, dan checklist migrasi.
- [x] Jalankan `gofmt` dan `go test ./...` setelah Go tersedia.
- [x] Jalankan `make build-ui` dan periksa output UI hasil build (`dist/ui/200.html` dan asset tersedia).
- [x] Jalankan `make build-go` dan smoke test binary Go pada port/data sementara.
- [x] Uji HTTP health, asset, dan route SPA memakai hasil build aktual.

**Kriteria selesai:** UI dan Go backend dapat dibangun terpisah; binary Go dapat
menyajikan UI yang dihasilkan build; semua test Go lulus. Fase ini tidak mengganti
entrypoint produksi.

### Fase 1 — MCP JSON-RPC dan tool inti

**Tujuan:** implementasi protokol MCP/JSON-RPC 2.0 di Go, lalu port capability inti
sebagai jalur vertikal pertama.

Checklist:

- [x] Implementasikan subset endpoint MCP HTTP stateless pada `MCP_HTTP_PATH`
      (default `/mcp`): JSON-RPC 2.0 POST request/notification, error, initialize,
      ping, tools/list, dan tools/call. GET/SSE, session ID, dan STDIO belum
      termasuk; parity penuh Streamable HTTP masih terbuka.
- [x] Definisikan representasi schema tool (`ToolField`), JSON Schema, registry,
      dan validasi input terpusat.
- [x] Port jalur vertikal empat tool inti: `read`, `write`, `bash`, dan `fs_find`.
- [x] Terapkan akses descriptor-relative Linux menggunakan `openat` per komponen,
      `O_NOFOLLOW`, dan operasi rename relatif descriptor; ini padanan aman untuk
      kebutuhan `RESOLVE_NO_SYMLINKS` tanpa dependency eksternal.
- [x] Integrasikan control-plane SQLite: per-tool defaults, section policy,
      override, exposure, custom rule, approval gate, dan call logs untuk tool inti.
      `write`/`bash` sekarang selalu melewati gate approval/blocked; env opt-in Fase 1
      sudah dihapus. Tanpa store/control-plane, tool mutatif fail-closed.
- [x] Tambahkan regression tests untuk symlink/path traversal, schema, tool calls,
      timeout/output cap, auth, dan error/transport dasar. Race stress testing masih
      perlu ditambahkan.
- [x] Port tool catalog inti dan browser/agent tools (72 static tools), plus
      dynamic upstream tools; konfigurasi YAML dasar juga tersedia. Per-session
      cwd dan beberapa konfigurasi/runtime semantics masih memiliki gap parity.

**Implementasi Go saat ini:** HTTP endpoint membaca `TOOLSMITH_API_TOKEN`,
`TOOLSMITH_DEFAULT_CWD`, dan `MCP_HTTP_PATH` dari environment. API control-plane
minimal tersedia pada `/api/tools`, `/api/tools/:name`, `/api/tools/sections/:section/permission`,
`/api/approvals`, `/api/approvals/:id/approve|deny`, `/api/approvals/clear`, dan
`/api/tool-calls`. Semua endpoint memakai Bearer API token. Approval menunggu maksimal
10 menit, mendukung cancel request, dan riwayat selesai dibatasi 200 item di memory.
Approval dan call-log changes juga mem-publish dashboard events. `/api/tools` menampilkan
72 tool statis plus tool upstream yang sedang aktif; `/api/tool-calls` saat ini
mengembalikan 50 log terbaru tanpa filter/pagination. Custom rule validation mengecek field args terhadap schema
empat tool inti. Akses file Linux menolak symlink pada setiap komponen path. Build non-Linux tetap
compile tetapi operasi secure filesystem mengembalikan unsupported sampai backend
platform masing-masing tersedia.

**Kriteria selesai:** klien MCP dapat initialize dan menjalankan tool inti melalui
Go; jalur yang ditolak oleh policy lama tetap ditolak.

### Fase 2 — persistence dan Brain events

**Tujuan:** port state dan API yang membutuhkan persistence tanpa kehilangan atau
merusak data yang sudah ada.

Checklist:

- [x] Gunakan `modernc.org/sqlite` v1.64.0 (pure Go, tanpa CGO) melalui
      `database/sql`; pool dibatasi satu koneksi dan PRAGMA WAL, foreign keys,
      busy timeout, serta synchronous disetel saat startup.
- [x] Embed migrasi SQL `0000`–`0008` dan `_journal.json` yang sama persis dengan
      `src/control-plane/db/migrations`; runner mempertahankan timestamp `when`,
      SHA-256 hash, dan tabel `__drizzle_migrations` milik Drizzle.
- [x] Port repair khusus draft awal `0007_project_search` agar database lama
      mendapat kolom `title`/`status`, FTS5 `state`, trigger, dan isi indeks tanpa
      menghapus row Brain.
- [x] Verifikasi FTS5 saat runtime: tokenizer `unicode61 remove_diacritics 2`,
      trigger indeks memory/handoff/todo/summary, prefix multi-term, snippet, dan
      ranking BM25.
- [x] Implementasikan `/brain/v1/watch`: token replica di-hash SHA-256 dan
      diverifikasi terhadap `brain_peers`, masa berlaku, link hub, brain, replica,
      dan protocol; initial sequence watermark, notifikasi perubahan, heartbeat,
      batas 64 watcher, revocation event, serta cleanup saat disconnect.
- [x] Implementasikan baseline `/api/events`: `stream.ready`, `dashboard.snapshot`,
      event bus (termasuk `brain.updated`) dan heartbeat; dilindungi Bearer token.
- [x] Tambahkan shutdown signal untuk menutup subscriber SSE sebelum HTTP graceful
      shutdown, sehingga koneksi stream tidak menahan server hidup.
- [ ] Port API project/skills/credentials/upstream dan seluruh Brain journal,
      hub/replica exchange, pairing, conflict resolution, dan scheduler.
- [ ] Lengkapi dashboard SSE telemetry/process metrics serta `/api/events/watch`
      topic collectors; snapshot approvals dan event approval/call-log sudah tersedia,
      tetapi collectors lain belum dipindahkan.
- [ ] Uji concurrency/stress, crash recovery, WAL recovery, data terenkripsi,
      upgrade fixture database nyata yang disalin, dan rollback.
- [ ] Rencanakan backup, cutover, dan rollback sebelum database produksi disentuh.

**Detail implementasi:** `backend-go/internal/database/migrations/` adalah salinan
ter-embed sebagai SQL migration yang kompatibel dengan database lama. Setiap migrasi baru harus ditambahkan di kedua
lokasi dan journal harus tetap identik; hash dihitung atas byte SQL utuh seperti
Drizzle. Data directory mengikuti `TOOLSMITH_DATA_DIR`; fallback Go adalah `./data`
untuk `NODE_ENV=development`, `./.test-data` untuk `test`, dan `/var/lib/toolsmith`
untuk mode lain. Database baru dibuat dengan mode file `0600`; file database lama
mempertahankan permission yang sudah ada. Kompatibilitas lintas-runtime juga diuji:
Database yang sudah ada menggunakan journal migration lama; Go membuka/membaca row,
menjalankan FTS5 atas indeks yang sudah ada, dan menulis row dengan skema kompatibel
file yang sama dan membaca row Go. Seluruh fixture berada di direktori sementara;
tidak ada database produksi yang dibuka atau diubah.

**Batas kompatibilitas saat ini:** SSE Brain watch sudah memiliki wire format dan
autentikasi dasar sebelumnya, tetapi belum ada operasi Go yang menulis Brain journal
atau memanggil event bus dari write path; belum ada exchange/pairing/replica worker.
`/api/events` masih baseline event stream: tidak mengirim telemetry, process metrics,
atau `watch.data` topic. Endpoint tersebut belum menggantikan seluruh dashboard event API.
Control-plane juga belum menyediakan bulk tool API, tool catalog lengkap, log search/filter/pagination,
atau persistent approval history (approval state masih in-memory).

**Kriteria fase ini:** Go dapat membaca/menulis database sementara dengan skema dan
migration journal kompatibel, FTS5 berfungsi, serta endpoint SSE dasar teruji tanpa
menyentuh database produksi. Ini belum berarti parity control-plane/Brain selesai.

### Fase 3 — control-plane permissions, approvals, dan call logs

**Tujuan:** memusatkan policy enforcement di Go agar semua tool mutatif
menggunakan permission store yang sama, bukan env opt-in sementara.

Checklist:

- [x] Implementasikan permission mode `always_allow`, `require_approval`, `blocked`,
      dan `custom`; default per tool, section (`read_only`, `edit_delete`, `other`),
      per-tool override, reset override, dan always-ask `browser_upload_file`.
- [x] Pertahankan default `always_allow` untuk tool workflow, `keyboard_*`, `mouse_*`,
      `brave_container_list`, dan `brave_container_new_tab`; registry Go mencakup
      72 native tools dan tool upstream dinamis.
- [x] Port custom-rule v1: all/any, allow/require_approval/block, fallback action,
      tool.name/tool.risk/args paths, operators equals/contains/prefix/suffix/numeric,
      exists, in/not_in, serta validasi field terhadap schema tool yang terdaftar.
- [x] Enforce exposure saat `tools/list` dan `tools/call`; perubahan exposure/permission
      tersedia melalui API control-plane.
- [x] Port approval lifecycle: pending, approve, deny, expire (10 menit), cancel saat
      request dibatalkan, 200 history entries, dan approval endpoint.
- [x] Port call log persistence ke tabel `tool_call_logs`: request/session ID, args,
      status, approval, duration, result/error; event created/updated dipublikasikan
      ke dashboard SSE.
- [x] Hapus `TOOLSMITH_GO_ALLOW_WRITE` dan `TOOLSMITH_GO_ALLOW_BASH`; `write` dan
      `bash` sekarang fail-closed bila control-plane tidak tersedia dan memerlukan
      approval atau policy allow yang eksplisit.
- [x] Uji nyata database sementara: write approved, bash denied, exposure hide,
      permission reset, custom-rule allow, section policy, call logs, dan SSE events.
- [ ] Lengkapi bulk tool API, seluruh catalog/upstream policy, log filtering/search/
      pagination, session-scoped policy/cwd, dan kompatibilitas autentikasi dashboard.

**API Go saat ini:** `/api/tools` (72 native tools ditambah upstream aktif), `/api/tools/:name`,
`/api/tools/sections/:section/permission`, `/api/approvals`,
`/api/approvals/:id/approve|deny`, `/api/approvals/clear`, dan `/api/tool-calls`.
Semua memakai Bearer `TOOLSMITH_API_TOKEN`. Approval state mengikuti kontrak kompatibilitas yang diperlukan
masih in-memory; tool config, permission group, dan call logs tetap tersimpan di
SQLite yang sudah ada. Custom-rule conditions divalidasi terhadap schema seluruh tool yang terdaftar.

**Batas parity:** registry telah mencapai 72 tool; detail gap per domain dirinci di bawah. `/api/tool-calls` saat ini hanya mengembalikan 50 terbaru, belum ada filtering
atau pagination. Bulk settings, root-command whitelist, upstream tools, dashboard
session auth, dan seluruh admin response metadata belum dipindahkan.

### Fase 3A — port tool catalog (72 tools terdaftar; detail parity masih terbuka)

**Contoh core tools yang sudah terdaftar dan memiliki handler Go (bukan daftar lengkap):**

- Core/filesystem: `read`, `write`, `bash`, `find`, `grep`, `edit`, `fs_find`, `fs_grep`.
- Project: `project_list`, `project_context`, `project_search`, `project_summary`, `project_handoff`, `project_todo`.
- Desktop: `keyboard_type`, `keyboard_shortcut`, `mouse_move`, `mouse_click`, `mouse_scroll`, `shortcut`, `window_list`, `window_active`, `app_list`, `screenshot`.
- System: `system_info`, `hardware_info`, `capabilities`.
- Brave: `brave_container_list`, `brave_container_new_tab`.

Total registry saat ini: **72 tool names** termasuk core/filesystem, project, desktop, system, Brave, browser extension, upstream, skills, tunnels, project memory, extended, sudo, dan GitHub. Schema dasar, exposure, permission, approval dan call logging lewat control-plane Go yang sama. `keyboard_*` dan `mouse_*` memakai ydotool sebagai backend utama Linux; wtype/xdotool hanya fallback saat ydotool tidak tersedia. Shortcut compositor dikirim sebagai key event asli, tanpa dispatcher Hyprland. Saved shortcut memakai tabel `keyboard_shortcuts` yang sudah ada dan saat dijalankan memeriksa policy `keyboard_shortcut` lagi.

Project tools memakai tabel `projects`, `project_notes`, `project_todos`, `project_activity`, dan FTS5 yang sudah ada. Tidak ada migration baru. `project_memory` kemudian dipindahkan bersama Brain journal dan event capture; beberapa metadata/activity parity masih tertunda.

**Gap parity tool catalog yang masih terbuka:**

- Browser extension tool transport, upstream MCP tools, `project_memory`, skills, tunnels, sudo, extended tools, dan GitHub tool sudah masuk registry Go (total 72). Detail batas protokol dan perilaku yang belum identik ada pada bagian berikutnya.
- `window_list`/`window_active` masih memakai `hyprctl`; `screenshot` memakai `grim`. Dukungan desktop selain Hyprland/Linux dan adapter OS lain belum parity.
- Project tools belum menyamai seluruh detail implementasi sebelumnya: per-session folder tracking, seluruh dashboard project events, automatic handoff behavior, dan parent/nested-repository link detection.
- `fs_grep` memakai ripgrep dengan no-follow dan output cap, tetapi belum menyamai seluruh pinned-descriptor traversal sebelumnya.

**Validasi kelompok:** unit tests mencakup schema/registration, input desktop dengan executable ydotool palsu, saved-shortcut CRUD pada SQLite sementara, project CRUD/search/handoff pada database sementara, window/app/screenshot memakai executable fixture, system snapshot, grep/find/edit, dan Brave container lookup/URL validation. Pengujian input tidak mengirim event ke desktop aktif; executable ydotool fixture digunakan agar aman dan deterministik.

### Fase 3B — runtime OS, terminal, dan server collectors (baseline selesai; parity parsial)

**Implementasi yang sudah tersedia:**

- [x] Process inventory dan protected-process stop policy melalui Server Mode.
- [x] Terminal PTY/WebSocket dengan resize, input/output, snapshot, heartbeat, exit, cancellation, process-group cleanup, batas 64 session, buffer 256 KiB, dan idle cleanup 30 menit.
- [x] Linux desktop keyboard/mouse menggunakan ydotool sebagai backend utama; wtype/xdotool fallback hanya jika ydotool tidak tersedia. Shortcut compositor dikirim sebagai key event asli, tanpa dispatcher Hyprland.
- [x] Browser extension WebSocket/client manager dan 27 browser tools.
- [x] Upstream MCP stdio/HTTP lifecycle dan dynamic tool registration.
- [x] Tunnel lifecycle, skills, sudo command, project memory, extended tools, dan GitHub tool baseline.
- [x] Server Mode Console API untuk systemd, PM2, Docker, Nginx, ports, logs, schedules, disk, firewall, certificates, processes, dan protected actions.
- [x] Unit/integration tests untuk PTY, WebSocket, Server Mode, browser, upstream, project, desktop, dan command fixtures.

**Parity yang masih terbuka:** terminal sessions belum persisten lintas restart dan belum punya ownership terpisah per user; sudo-password privileged actions belum tersedia; PM2/systemd metrics dan event-driven log streaming masih kurang lengkap; firewall mutation tidak diekspos; certificate stores distro-specific belum seluruhnya dipindai; Docker SSH/TLS contexts belum didukung; Nginx parser bukan grammar penuh; desktop screenshot/window/app discovery masih Linux/Hyprland-specific; tunnel readiness/stop completion dan upstream server-initiated MCP requests/notifications belum parity penuh. Lihat rincian pada bagian terminal, Server Mode, browser, dan upstream di bawah.

### Fase 4 — CLI, release, instalasi, dan cutover

**Tujuan:** menyediakan backend Go yang dapat dipasang dan diperbarui secara aman, dengan Bun terbundel khusus untuk JavaScript `eval` (tanpa Node).

Checklist implementasi:

- [x] CLI Go satu binary untuk `install`, `update`, `rollback`, `start`, `stop`, `restart`, `status`, `logs`, `uninstall`, `version`, dan `help`.
- [x] Self-update mengambil GitHub latest stable release, memilih asset sesuai OS/arsitektur, memverifikasi entri SHA-256 tepat di `SHA256SUMS`, lalu menolak checksum hilang, duplikat, invalid, atau mismatch sebelum mengekstrak/menjalankan binary.
- [x] Ekstraksi archive menolak path traversal, symlink, dan tipe entry tidak didukung; release metadata/tag/version divalidasi.
- [x] Update mempertahankan config/data, menyimpan binary/UI/release metadata sebelumnya, mengganti binary secara atomic, dan menyediakan `toolsmith rollback`.
- [x] Installer Linux membuat `~/.toolsmith/{app,bin,config,data}`, symlink `~/.local/bin/toolsmith`, dan systemd user unit `toolsmith.service`; Android/Termux membuat `$PREFIX/var/service/toolsmith/run` dan `log/run`, lalu menjalankan `sv-enable toolsmith` agar auto-start serta `sv up toolsmith`. CLI `start`/`stop`/`restart`/`status`/`logs` memakai `sv` dan log `tail` di `$PREFIX/var/log/sv/toolsmith/current`; uninstall menonaktifkan dan menghapus service/log. Installer mencoba `pkg install termux-services`; kegagalan package hanya memberi instruksi manual dan tidak membatalkan pemasangan binary. Windows membuat launcher `.cmd` dan macOS membuat symlink user-bin; keduanya tidak mendaftarkan background service.
- [x] Go config loader membaca YAML yang kompatibel dengan field konfigurasi utama dan mempertahankan prioritas environment variable di atas file.
- [x] Release packaging cross-compile `linux/amd64`, `linux/arm64`, `android/arm64`, `windows/amd64`, `darwin/arm64`, dan `darwin/amd64`; tiap archive berisi binary native (Windows `.exe`), static UI, release metadata, license/notice. Bun 1.4.0, ast-grep 0.51.4, dan GitHub CLI 2.108.0 ikut dibundel pada Linux/Windows/macOS; Android memakai paket Bun dan gh Termux yang dipasang otomatis. ast-grep dicoba melalui `pkg install ast-grep`, tetapi paket tersebut belum ada pada indeks Termux main yang diverifikasi saat ini. GitHub workflow menyertakan ydotool bundle hanya pada dua archive Linux.
- [x] Bundle ast-grep 0.51.4 and GitHub CLI 2.108.0 in desktop release archives; installer copies them to the Toolsmith bin directory and exposes `ast-grep`/`gh` on user PATH. GitHub auth is one-time via `gh auth login`, with explicit unauthenticated `auth_status` response. Termux installs `gh` from `pkg`; ast-grep is best-effort because the package is absent from the verified Termux main index.
- [x] GitHub Actions release workflow meng-cross-compile enam target dan mengunggah archive plus satu `SHA256SUMS`; workflow hanya berjalan saat tag `v*` dipush. Pekerjaan lokal fase ini tidak membuat tag atau publish release.
- [x] Unit tests untuk checksum valid/mismatch, path traversal, update terhadap fake local release, preservasi config/data, backup UI/binary, rollback, YAML config, dan simulasi Termux (`PREFIX`/`HOME` sementara serta `pkg`/`sv`/`sv-enable` palsu), termasuk fallback ketika `pkg install termux-services` gagal.
- [ ] Uji clean install/update dan lifecycle service pada perangkat Android/Termux nyata; simulasi dan cross-compile Android bukan pengganti runtime acceptance test.
- [ ] Lengkapi parity CLI: nightly channel/fallback main, `setup-input`/ydotool daemon setup, `setup-token`, `reset-password`, legacy `.env` migration, dan interaksi desktop input optional.
- [ ] Rehearse rollback terhadap instalasi disposable yang menjalankan service, termasuk kegagalan service start sesudah update.
- [ ] Jalankan acceptance suite Go dan observability gate sebelum deployment production.
- [ ] Cutover service hanya setelah persetujuan eksplisit; jangan restart production sebagai bagian otomatis dari build/test.

**Perintah CLI Go:**

```sh
toolsmith install
toolsmith install 0.13.7          # exact version; optional leading v
toolsmith install v0.13.8-nightly.9  # exact nightly/prerelease
# With an existing install, install VERSION can upgrade or downgrade.
toolsmith update                  # latest stable release
toolsmith rollback
toolsmith start | stop | restart | status | logs
toolsmith uninstall              # mempertahankan config dan data
toolsmith uninstall --purge      # menghapus seluruh ~/.toolsmith
```

`install.sh` tetap bootstrap Linux/systemd: menginisialisasi user manager/lingering, mengunduh archive target, memverifikasi `SHA256SUMS`, lalu menyerahkan instalasi ke `toolsmith install --bundle`. Android/Termux memakai `termux-services`: service runit ada di `$PREFIX/var/service/toolsmith`, perintah lifecycle memakai `sv`, dan log dibaca dari `$PREFIX/var/log/sv/toolsmith/current`. Jika `termux-services` belum ada, installer mencoba memasangnya dan memulai `service-daemon` bila belum aktif; bila gagal, binary dan service scripts tetap terpasang serta CLI memberi instruksi manual (`pkg install termux-services && service-daemon start && sv-enable toolsmith`). Pada Windows/macOS, pengguna mengunduh archive yang cocok, mengekstrak, lalu menjalankan `toolsmith.exe install --bundle .` atau `./toolsmith install --bundle .`; proses server harus dihentikan/dijalankan ulang manual.

**Termux services:** Setelah `pkg install termux-services`, restart shell/Termux bila daemon service belum aktif. Service memakai runit dengan `run` foreground dan logger `svlogger`; `sv-enable toolsmith` menghapus marker `down` dan memulai service. CLI menggunakan `SVDIR=$PREFIX/var/service` secara eksplisit.

**Rollback:** `toolsmith update` menyimpan binary lama sebagai `~/.toolsmith/bin/toolsmith-go.previous`, UI lama sebagai `~/.toolsmith/app/ui.previous`, dan metadata lama sebagai `release.json.previous`. `toolsmith rollback` menghentikan user service, memulihkan ketiganya, lalu memulai service. Config dan SQLite data tidak dipindahkan atau dimigrasikan oleh updater. Simpan backup eksternal sebelum cutover; jangan menganggap rollback binary dapat membatalkan perubahan skema/data yang dilakukan versi baru.

**Cutover gate:** verifikasi build/test lintas target, checksum release, clean install/update/rollback pada host disposable, backup database, parity Console/browser/terminal, dan health/log observability. Saat cutover manual, hentikan runtime lama sesuai runbook, arahkan service/launcher ke binary Go, validasi `/health`, MCP, Console, browser extension, terminal, dan data. Jangan menjalankan dua runtime sebagai writer bersamaan pada data directory yang sama.

**Kriteria selesai:** release Go terverifikasi dan alur install/update/rollback teruji pada host disposable; production cutover tetap merupakan tindakan terpisah yang memerlukan persetujuan eksplisit.

## Validasi parity akhir (31 Desember 2026)

Validasi runtime dilakukan terhadap binary Go yang dibangun dari branch `go-migration`
HEAD `259372f`, pada port `127.0.0.1:48791`, workspace dan SQLite database baru di
`/tmp`. Tidak ada data directory, database, service, atau konfigurasi production yang
dibuka. Server dihentikan setelah pengujian.

### Hasil runtime Go

| Area | Hasil | Bukti pengujian |
|---|---|---|
| HTTP health | PASS | `GET /health` mengembalikan 200 dan `status: ok`. |
| Console SPA | PASS (serving) | Root SPA mengembalikan HTML 200; static asset/fallback dilayani oleh handler Go. Ini bukan pengujian seluruh interaksi dashboard. |
| MCP initialize | PASS | JSON-RPC 2.0 initialize berhasil. |
| MCP tools/list | PASS | 72 native tools; saat fake upstream aktif hasil menjadi 73 termasuk satu tool upstream. |
| MCP tools/call read | PASS | Membaca fixture yang dibuat khusus di workspace sementara. |
| MCP tools/call system_info | PASS | Menghasilkan system snapshot. |
| Approval flow | PASS | `write` tertahan pada pending approval, approval endpoint menyetujui, write berjalan, lalu read mengonfirmasi hasil. |
| Fake upstream stdio | PASS | Fake MCP server melakukan initialize, tools/list, dan `fake__echo` tools/call melalui proses child terisolasi. |
| Terminal PTY | PASS | API create, WebSocket snapshot, input, output, resize, dan DELETE cleanup. |

### Perbandingan katalog saat migrasi

Perbandingan AST pada `src/modules/mcp/tools/*.ts` menemukan 69 nama yang diregistrasikan
langsung melalui `registerExposedTool`, ditambah tiga nama browser (`browser_back`,
`browser_forward`, `browser_reload`) yang diregistrasikan melalui loop dinamis. Total
Katalog baseline saat migrasi berjumlah 72. Himpunan nama baseline dan 72 nama native Go sama; tidak ada
nama native yang hilang atau ekstra. Tool upstream tidak masuk hitungan statis karena
bergantung pada server yang dikonfigurasi dan aktif.

### Extension dan upstream eksternal

- Extension unit tests: **56 pass, 0 fail**.
- Live extension pada browser profile terisolasi: **tidak dijalankan**. Chrome/Chromium
  tidak tersedia pada host ini; Firefox tersedia tetapi manifest extension memakai
  Manifest V3 `background.service_worker`, sehingga Firefox bukan target valid untuk
  acceptance test extension Chromium. Tidak ada extension production yang disentuh.
- Fake upstream stdio: **PASS** pada server Go yang sedang berjalan.
- Upstream sungguhan: **tidak diuji**. Tidak ada upstream non-production yang disediakan
  untuk sesi ini; `npx`/`npm` juga tidak tersedia untuk menjalankan fixture package
  Sequential Thinking. Tidak menggunakan credential atau konfigurasi upstream production.

### Validasi build dan test

- `gofmt`: PASS.
- `go vet ./...`: PASS.
- `go test ./...`: PASS.
- `make build-go`: PASS.
- `make build-ui`: Bun/Vite/SvelteKit static UI build.
- Release runtimes: Bun 1.4.0, ast-grep 0.51.4, and GitHub CLI 2.108.0 are
  bundled beside Toolsmith for Linux/Windows/macOS. Android resolves Bun and gh
  from Termux packages; ast-grep depends on a Termux package being available.
  GitHub users authenticate once with `gh auth login`; Toolsmith reuses gh's
  saved credentials and `auth_status` reports when login is required.
- The previous TypeScript regression suite was run during the migration before
  its retired source and tests were removed. Its historical result is not a
  current validation gate for this Go-only branch.

### Sisa parity yang belum selesai

1. MCP transport Go masih subset HTTP stateless: belum ada Streamable HTTP session,
   GET/SSE, STDIO server transport, `Mcp-Session-Id` lifecycle, dan notifikasi
   `tools/list_changed` setara SDK. Header session yang dikirim client belum menjadi
   session manager penuh.
2. Dashboard/control-plane API belum parity penuh: bulk settings, autentikasi dashboard
   yang mengikuti session/cookie sebelumnya, approval history persisten, call-log
   filter/search/pagination, dan telemetry/topic collectors masih terbatas.
3. Brain: hub/replica pairing, invitation, journal exchange, snapshot, conflict
   detection/resolution, dan event capture local write path sudah dipindahkan pada
   branch ini. Background scheduler/watch reconnect, hub-side peer management/revoke
   console actions, dan crash-recovery parity masih belum lengkap; replica sync
   otomatis berjalan saat join dan selebihnya melalui retry/manual trigger.
4. Terminal: metadata/output session tersimpan di SQLite dan dipisahkan dengan hash
   bearer-token owner. Proses OS yang masih hidup tidak dapat dipulihkan setelah
   backend restart; satu server bearer token tetap merupakan satu ownership domain,
   bukan isolasi per login user. Windows ConPTY sudah diimplementasikan tetapi
   memerlukan runtime test pada Windows asli.
5. Browser: protocol dan 27 tool terdaftar, tetapi live extension belum diuji dalam
   sesi ini; perilaku aktual tetap bergantung pada versi extension dan browser.
6. Upstream: fake stdio telah diuji; upstream sungguhan belum diuji. Server-initiated
   MCP requests/notifications, dynamic capability negotiation, dan seluruh detail
   reconnect/session semantics belum parity penuh.
7. Server Mode: PM2/systemd metrics dan log streaming belum lengkap; firewall mutation
   tidak diekspos; certificate stores distro-specific belum seluruhnya dipindai;
   Docker SSH/TLS contexts belum didukung; parser Nginx bukan grammar penuh.
8. Desktop/OS: screenshot/window/app discovery masih Linux/Hyprland-specific; adapter
   Windows/macOS memiliki installer manual-process, tetapi secure filesystem primitives dan desktop input native masih Linux-only; interactive PTY tersedia di Linux/macOS dan Windows ConPTY; Windows masih menunggu runtime acceptance test. CLI `setup-input`/ydotool daemon + uinput permission,
   `setup-token`, `reset-password`, nightly fallback, dan legacy `.env` migration
   masih tertunda.
9. CLI release: clean install/update/rollback pada host systemd disposable belum
   direhearse end-to-end; cross-build Android tidak berarti installer systemd Android
   didukung. CI ydotool cross-build/bundling masih perlu diverifikasi pada runner.
10. Filesystem: `fs_grep` memakai ripgrep no-follow dan output cap, tetapi belum
    menyamai seluruh pinned-descriptor traversal sebelumnya.

**Kesimpulan:** katalog statis Go berisi 72 native tools, dan jalur
runtime inti yang diuji pada lingkungan sementara berhasil. Ini belum membuktikan
full parity atau kesiapan deployment production. Extension live, upstream sungguhan,
test integrasi eksternal yang belum dijalankan, serta beberapa API/transport
parity di atas tetap menjadi acceptance gate.

## Fase browser extension Go (31 Desember 2026)

- Endpoint `GET /browser/ws` menggunakan WebSocket dan mempertahankan protokol extension yang kompatibel: pesan pertama `auth` dengan bearer token, `clientId`, `label`, dan `version`; balasan `auth_ok` / `auth_error`; command `command` dan jawaban `result` dikorelasikan dengan UUID.
- Autentikasi menerima `TOOLSMITH_API_TOKEN` atau OAuth access token SQLite (`oauth_tokens`) yang belum kedaluwarsa, memiliki scope `mcp:tools`, dan cocok dengan resource URL seperti aturan OAuth MCP.
- Browser client manager menangani beberapa extension, pemilihan client ID/label, reconnect replacement, auth timeout, command timeout, ping/pong, cancellation, disconnect cleanup, dan graceful shutdown.
- Port 24 tool yang dideklarasikan langsung di `browser.ts` plus 3 tool navigasi (`browser_back`, `browser_forward`, `browser_reload`) yang dideklarasikan melalui loop; total 27 browser tools. Schema JSON, nama method, parameter camelCase, ref normalization, timeout khusus, screenshot image content, upload restrictions, dan saved credential decrypt disediakan.
- `browser_upload_file` mempertahankan pembatasan file/workspace dan selalu memerlukan approval. Browser tools lain default always-allow sesuai kontrak Toolsmith. Credential disimpan tetap terenkripsi AES-256-GCM format `iv.tag.ciphertext`.
- Pengujian memakai fake WebSocket clients serta `httptest` server port ephemeral. Tidak ada perubahan pada repo `toolsmith-extension`.
- Parity yang belum lengkap: OAuth public-origin handling telah dipindahkan untuk skenario forwarded host, TLS, loopback, dan `MCP_PUBLIC_URL`, tetapi belum diuji lewat reverse proxy nyata; browser activity/dashboard event feed belum dipindahkan; exact Zod descriptions dan seluruh detail schema belum semuanya identik; MCP session lifecycle/notifications belum parity penuh. Extension protocol command transport tetap kompatibel.

## Risiko dan mitigasi

| Risiko | Dampak | Mitigasi / gate |
|---|---|---|
| Perbedaan kontrak MCP/JSON-RPC | Klien gagal initialize atau tool result berubah | Golden tests, protocol conformance, uji klien nyata |
| Permission/approval terlewati saat port | Eksekusi tool tanpa izin | Satu enforcement boundary; test allow/deny untuk setiap tool |
| Path traversal, symlink, TOCTOU | Akses file di luar workspace | openat2, descriptor-relative operations, race/security tests |
| SQLite driver/FTS5 tidak kompatibel | Search atau database gagal | FTS5 dan migrasi diuji dengan modernc pada database sementara; tetap perlu fixture salinan DB versi lama, concurrency dan crash-recovery tests |
| Salinan migrasi Go berbeda dari implementasi sebelumnya | Migrasi Go harus menjaga journal/hash database lama | File SQL dan journal saat ini disalin byte-identik; setiap migrasi mendatang wajib disinkronkan dan diuji hash/timestamp |
| SSE Go belum parity penuh | Dashboard/replica kehilangan telemetry, collectors, atau recovery | Hanya `/brain/v1/watch` dan baseline `/api/events` yang dipindah; exchange, dashboard collectors, dan replica scheduler masih tertunda |
| Enkripsi atau format config berubah | Data/secret lama tidak dapat dibaca | Port format secara byte-compatible; fixture lama; jangan rotasi key |
| HTTP/SSE/WebSocket lifecycle berbeda | Session bocor, reconnect hilang, stream macet | Cancellation, backpressure, disconnect dan shutdown tests |
| Perilaku OS tidak seragam | Fitur bekerja hanya di Linux atau berbeda antar platform | Build tags/adaptor OS dan matriks test per platform |
| Integrasi extension/upstream berubah | Browser dan MCP eksternal terputus | Pertahankan wire protocol, auth, reconnect, dan compatibility tests |
| Binary Go dan packaging resource | File UI/migration/license hilang dari release | Artifact manifest, checksum, clean install dan upgrade tests |
| Dua runtime selama migrasi | Port/API/data memiliki dua sumber kebenaran | Fase berdampingan hanya untuk parity; tentukan satu writer dan cutover gate |
| Migrasi produksi terlalu dini | Downtime atau kehilangan data | Backup, rollback rehearsal, persetujuan eksplisit sebelum cutover |

## Aturan validasi

Jalankan pemeriksaan sesuai fase dan laporkan pemeriksaan yang tidak dapat dilakukan;
jangan menyebut validasi lengkap jika toolchain tidak tersedia.

```sh
# # Go backend
cd backend-go
gofmt -w ./cmd ./internal
go test ./...
go vet ./...

# Build artifacts from repository root
make build-ui
make build-go
make build-migration
make package-go-release VERSION=0.13.7 COMMIT=<sha>

# Final repository hygiene
git diff --check
git status --short
```

Build/test tidak boleh mengubah database pengguna, menginstal atau restart service,
menyentuh production, melakukan commit, atau push. Cutover dan migrasi data produksi
memerlukan persetujuan terpisah.

## Fase upstream MCP dan agent tools Go (31 Desember 2026)

- Upstream manager membaca `upstream_servers` dari SQLite, mendekripsi `auth_secret` dan environment AES-256-GCM (format `iv.tag.ciphertext`), dan tidak mewariskan environment rahasia proses Toolsmith ke child stdio. Environment child dibatasi ke variabel runtime umum plus nilai yang dikonfigurasi eksplisit.
- Transport upstream stdio memakai JSON-RPC newline framing; Streamable HTTP memakai initialize/initialized, `Mcp-Session-Id`, negotiated `MCP-Protocol-Version`, JSON atau SSE response, custom headers, Bearer/API-key auth, dan best-effort DELETE untuk mengakhiri session.
- Koneksi single-flight, retry connect (0/500/1500 ms), lazy reconnect dan satu retry pada transport failure. `tools/list` me-refresh daftar server aktif, menghubungkan server baru, menerapkan perubahan konfigurasi, dan melepas tool server yang disabled/dihapus. Nama tool `server__tool`; JSON Schema top-level diteruskan dan schema field dipakai untuk validasi; policy/exposure Toolsmith tetap berlaku, katalog API policy ikut menyegarkan tool upstream aktif, dan risk upstream mengikuti `readOnlyHint` (low atau medium).
- Port tambahan: `skill_list`, `skill_load`, `tunnel_list/start/stop/status`, `sudo_exec`, `glob`, `eval`, `context_notes`, `todo`, `wait`, `ast_grep`, `ast_edit`, `github`, dan `project_memory`. `sudo_exec` memakai password terenkripsi dan exact enabled root-command rule membypass approval, tetapi tetap menghormati policy blocked. `project_memory` menulis event journal dan menandai pending untuk brain replica sesuai kategori.
- Test menggunakan upstream palsu `httptest`, child stdio Python palsu, database SQLite sementara, reconnect, auth, protocol header, dynamic add/disable, session notes/todo, brain event, dan root-command policy. Tidak menghubungkan upstream production.
- Parity yang masih tertunda: tidak ada HTTP API CRUD/reconnect eksplisit untuk upstream server di Go; perubahan konfigurasi terdeteksi saat `tools/list` atau pemanggilan tool, sedangkan perubahan tool list eksternal membutuhkan reconnect/config change. Server-initiated MCP requests/notifications (sampling, roots, `tools/list_changed`) dan persistent GET SSE stream belum didukung. Schema nested JSON Schema diteruskan ke klien, tetapi validasi Go belum setara penuh dengan Zod. `ast_grep`/`ast_edit` sekarang memakai secure descriptor-relative file walk, membaca file tanpa mengikuti symlink, memproses AST per file, dan menulis rewrite melalui atomic write; bahasa dideteksi dari ekstensi. `eval`/`github` belum memakai seluruh command-scope dan managed-process group behavior. Tunnel lifecycle belum menunggu URL ready atau stop completion sesuai kontrak Toolsmith. `project_memory` sudah menulis brain journal event termasuk pending replica, tetapi belum mencakup similar-entry suggestions dan seluruh metadata/activity parity. `sudo_exec` belum mendukung semua aturan command-scope OS dan managed process group behavior.

## Fase 3 — Terminal PTY dan Server Mode Console (31 Desember 2026)

### Terminal PTY
- `GET/POST /api/terminals`, `DELETE /api/terminals/:id`, dan WebSocket `GET /api/terminal/socket?id=<id>` memakai bearer token yang sama dengan API Go.
- Terminal memakai `creack/pty`, shell interaktif, ukuran awal 80×24, resize `cols`/`rows`, input, output, snapshot, ping/pong, dan exit message. Maksimum 64 session; output buffer dibatasi 256 KiB per session.
- Project scope memvalidasi `cwd` berada di dalam `workspaceRoot` setelah resolusi symlink. Invalid workspace root tidak membocorkan daftar terminal project lain.
- Saat tersedia, shell dijalankan dalam user systemd scope (`systemd-run --user --scope --quiet --collect`) dengan user bus environment. Probe aman memakai `true`; fallback langsung ke shell jika user scope tidak tersedia. `TOOLSMITH_SCOPE_COMMANDS=0` menonaktifkan scope wrapper.
- Session yang terputus otomatis dibersihkan setelah 30 menit secara default (`TOOLSMITH_TERMINAL_IDLE_TIMEOUT_MS` dapat mengubahnya). Delete dan server shutdown menutup PTY serta menghentikan process group.

### Server Mode API
- Semua endpoint memakai bearer auth dan dipasang pada `/api/server/` saat SQLite store tersedia.
- Ported endpoints: `overview`, `service`, `logs`, `logs/stream`, `ports`, `nginx/summary`, `log-files`, `schedule`, `disk`, `disk/folders`, `security/firewall`, `security/certificates`, `processes`, `processes/stop`, dan `actions/{settings,history,available,run,docker-prune}`.
- Service discovery menggunakan systemd (system + user), PM2, Docker Engine HTTP API (Unix socket atau `DOCKER_HOST` HTTP/TCP), dan Nginx config parser. Docker service details, stats, multiplexed logs, Compose project label, Docker disk usage, lifecycle actions, and prune use Engine API rather than invoking Docker CLI.
- Process inventory reads `/proc`, includes CPU/memory/thread/user/start time/cgroup metadata, maps Docker cgroups to container names, caches for 2 seconds, and uses PID plus start-tick validation before signalling. Protected kernel/system/Toolsmith processes are blocked; critical process termination requires typed confirmation.
- Server actions are disabled by default and persisted in SQLite workspace preferences. Action history is bounded to 100 records. Docker prune is limited to dangling images and unused build cache; it does not prune volumes or containers.
- Nginx site discovery reads `nginx -T`, supports `TOOLSMITH_NGINX_CONF`, and extracts server names, listen ports, roots, proxy targets, access/error logs, and certificate paths. Nginx reload validates configuration before asking systemd to reload.

### Validation and remaining parity gaps
- Unit tests cover PTY lifecycle, resize, input/output, WebSocket protocol/auth, project root boundaries, systemd-scope command construction, server-mode routes, systemd/PM2/Nginx fake command outputs, Docker Engine fake HTTP API, Docker log multiplexing, disk parsing, action policy, and process safety.
- Still not fully at feature parity: terminal API persists session metadata/output, but cannot restore live OS processes after backend restart; owner scope is based on the configured bearer token rather than separate dashboard identities; systemd user-scope availability depends on the service account's user manager; sudo-password based privileged actions are not ported (system services/Nginx actions require Go process root); PM2/systemd metrics and event-driven log streaming are less complete than TS; firewall rule mutation is intentionally not exposed; certificate discovery currently reads Nginx and Let's Encrypt paths but does not parse every distro-specific certificate store; process CPU sampling is an approximation based on `/proc` ticks; Docker `DOCKER_HOST` supports Unix and HTTP/TCP but not SSH/TLS credential contexts; Nginx parser handles common server directives but is not a full Nginx grammar; live event-watch POST remains on existing dashboard-event fallback/polling behavior.


## Fase 4 — Brain pairing, terminal persistence, Windows ConPTY, admin session (1 Januari 2027)

### Brain
- Added `internal/brain` and authenticated project endpoints `/api/projects/:id/brain/{status,memory,history,archives,peers,pending,conflicts,hub,invite,join,resolve,retry,disconnect}`.
- Hub invitation is one-time, expires after 10 minutes, and stores only a digest. Pairing provisions a distinct replica credential; `/brain/v1/{preview,join,exchange,leave}` requires that credential and validates protocol version, replica identity, allowed categories, journal ancestry and bounded request size.
- Hub/replica setup seeds a snapshot of selected summary, handoff, todo, decision and knowledge records. Journal events are append-only; divergent tips are surfaced as conflicts, and resolution must submit the exact current tip revisions.
- `project_memory` publishes Brain change events after its SQLite transaction commits. Local and incoming journal events update the project projections.
- Remaining: persistent watch/reconnect scheduler and automatic ongoing sync are not fully ported. Initial join syncs once; later sync can be triggered by `retry`. Full peer revoke/recovery and exhaustive TypeScript edge-case parity still require additional work.

### Terminal
- Session metadata and bounded output history are stored in `terminal_sessions` with an owner key derived from the server bearer token. Manual delete removes the record; backend shutdown preserves an exited snapshot. Restart marks stale `running` records as exited because the OS process/PTY cannot be safely reattached.
- Linux PTY tests cover create/input/output/dispose and metadata restoration. Project-scope cwd validation remains enforced.
- Windows now uses ConPTY through `github.com/aymanbagabas/go-pty` with input/output, resize, process wait, WebSocket lifecycle and SQLite history. Cross-compilation and a Windows-only runtime test are present; actual Windows execution was not available in this Linux session.
- Ownership is server-token scoped, not per dashboard login: all callers holding the same configured bearer token share one terminal owner namespace.

### Admin OAuth session
- `toolsmith_admin_sessions` now stores only `token_hash` and `expires_at`, matching the TypeScript SQLite table shape. Raw cookie tokens are never persisted. Expired rows are pruned and rejected; sessions survive handler recreation/restart when the same SQLite file is reused.
- Username remains resolved from the configured OAuth admin environment, matching the Go auth configuration. No credential or production database was accessed.

### Validation
- Added tests for Brain hub invitation, preview/join, journal exchange, snapshot, conflict detection/resolution, stale-tip rejection, malformed journal events, API bearer authentication and replica initial sync.
- Added tests for terminal SQLite persistence/owner separation and admin session persistence/expiry/TypeScript schema compatibility.
- Windows-only ConPTY runtime test is compile-checked on this host, not executed on Windows hardware/runtime.
- No Dev server restart, production access, commit or push was performed.
