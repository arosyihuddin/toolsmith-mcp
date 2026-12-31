# Go migration plan

Status: **Fase 3 diimplementasikan sebagian**: MCP/control-plane dan sebagian tool catalog sudah berjalan di Go; parity backend belum tercapai. Dokumen ini adalah rencana migrasi bertahap untuk
repository `toolsmith-mcp`; bukan pernyataan bahwa seluruh backend TypeScript sudah
digantikan Go.

## Tujuan dan batas migrasi

- Mengganti runtime backend Toolsmith dari Bun/TypeScript ke Go secara bertahap.
- Mempertahankan kontrak MCP, HTTP API, konfigurasi, data pengguna, permission,
  approval, dan lifecycle resource.
- Tetap menggunakan `src/ui/` sebagai internal SvelteKit SPA. Ini **bukan**
  repository frontend Toolsmith Console terpisah (`toolsmith-console`).
- Menghindari dua runtime permanen setelah cutover: TypeScript tetap menjadi
  baseline pembanding selama migrasi, lalu dipensiunkan setelah parity dan rollback
  tervalidasi.
- Tidak mengubah database produksi, deployment, service aktif, atau data pengguna
  hanya untuk menyelesaikan fase implementasi.

## Struktur dan build saat ini

Backend lama berada di `src/`, dengan domain di `src/modules/`, infrastruktur
control-plane di `src/control-plane/`, serta composition root di `src/app.ts`
dan `src/index.ts`.

Internal UI berada di `src/ui/` dan dibangun oleh Vite + SvelteKit
`@sveltejs/adapter-static`. Konfigurasi sekarang menulis halaman dan asset ke
`dist/ui/`, dengan fallback bernama `200.html`. Jangan mengubah nama fallback
tanpa memperbarui handler Go dan menguji hasil build nyata.

Perintah build yang ada tetap dipertahankan:

- `bun run build:ui` — hanya membangun UI ke `dist/ui/`.
- `bun run build` / `make build` — build server Bun/TypeScript yang sekarang,
  termasuk UI dan salinan migration SQL ke `dist/migrations/`.

Perintah tambahan untuk migrasi:

- `make build-ui` — alias eksplisit untuk build internal SPA.
- `make build-go` — menjalankan `scripts/build-go.sh`, menghasilkan
  `dist/toolsmith-go` dari module `backend-go/`.
- `make build-migration` — menjalankan build UI lalu build Go.
- `GO=/path/to/go make build-go` — memilih binary Go tertentu.

Target Go sengaja tidak dimasukkan ke target `build` lama agar workflow Bun yang
ada tetap dapat dijalankan di mesin yang belum memasang Go. Semua output berada
di `dist/` yang sudah di-ignore Git.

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
- [x] Tambahkan script build Go yang tidak mengubah build TypeScript lama.
- [x] Dokumentasikan peta modul, fase, risiko, dan checklist migrasi.
- [ ] Jalankan `gofmt` dan `go test ./...` setelah Go tersedia.
- [x] Jalankan `make build-ui` dan periksa output UI hasil build (`dist/ui/200.html` dan asset tersedia).
- [ ] Jalankan `make build-go` dan smoke test binary Go.
- [ ] Uji HTTP health, asset, dan route SPA memakai hasil build aktual.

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
- [ ] Lengkapi parity tool runtime: per-session cwd, seluruh tool catalog dan
      upstream tools, serta konfigurasi YAML. Approval/exposure/logging baseline
      sudah terpasang untuk empat tool inti.

**Implementasi Go saat ini:** HTTP endpoint membaca `TOOLSMITH_API_TOKEN`,
`TOOLSMITH_DEFAULT_CWD`, dan `MCP_HTTP_PATH` dari environment. API control-plane
minimal tersedia pada `/api/tools`, `/api/tools/:name`, `/api/tools/sections/:section/permission`,
`/api/approvals`, `/api/approvals/:id/approve|deny`, `/api/approvals/clear`, dan
`/api/tool-calls`. Semua endpoint memakai Bearer API token. Approval menunggu maksimal
10 menit, mendukung cancel request, dan riwayat selesai dibatasi 200 item di memory.
Approval dan call-log changes juga mem-publish dashboard events. `/api/tools` hanya
menampilkan empat core tools; `/api/tool-calls` saat ini mengembalikan 50 log terbaru
tanpa filter/pagination. Custom rule validation mengecek field args terhadap schema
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
ter-embed dari migration TypeScript. Setiap migrasi baru harus ditambahkan di kedua
lokasi dan journal harus tetap identik; hash dihitung atas byte SQL utuh seperti
Drizzle. Data directory mengikuti `TOOLSMITH_DATA_DIR`; fallback Go adalah `./data`
untuk `NODE_ENV=development`, `./.test-data` untuk `test`, dan `/var/lib/toolsmith`
untuk mode lain. Database baru dibuat dengan mode file `0600`; file database lama
mempertahankan permission yang sudah ada. Kompatibilitas lintas-runtime juga diuji:
Bun membuat database dengan migrasi TypeScript, Go membuka/membaca row lama,
menjalankan FTS5 atas indeks yang dibuat Bun, menulis row, lalu Bun membuka ulang
file yang sama dan membaca row Go. Seluruh fixture berada di direktori sementara;
tidak ada database produksi yang dibuka atau diubah.

**Batas kompatibilitas saat ini:** SSE Brain watch sudah memiliki wire format dan
autentikasi dasar TypeScript, tetapi belum ada operasi Go yang menulis Brain journal
atau memanggil event bus dari write path; belum ada exchange/pairing/replica worker.
`/api/events` masih baseline event stream: tidak mengirim telemetry, process metrics,
atau `watch.data` topic. Endpoint tersebut belum menggantikan seluruh dashboard event API.
Control-plane juga belum menyediakan bulk tool API, tool catalog lengkap, log search/filter/pagination,
atau persistent approval history (approval state TypeScript juga in-memory).

**Kriteria fase ini:** Go dapat membaca/menulis database sementara dengan skema dan
migration journal kompatibel, FTS5 berfungsi, serta endpoint SSE dasar teruji tanpa
menyentuh database produksi. Ini belum berarti parity control-plane/Brain selesai.

### Fase 3 — control-plane permissions, approvals, dan call logs

**Tujuan:** pindahkan policy enforcement TypeScript ke Go agar semua tool mutatif
menggunakan permission store yang sama, bukan env opt-in sementara.

Checklist:

- [x] Implementasikan permission mode `always_allow`, `require_approval`, `blocked`,
      dan `custom`; default per tool, section (`read_only`, `edit_delete`, `other`),
      per-tool override, reset override, dan always-ask `browser_upload_file`.
- [x] Pertahankan default `always_allow` untuk tool workflow, `keyboard_*`, `mouse_*`,
      `brave_container_list`, dan `brave_container_new_tab`. Tool selain empat core
      belum terdaftar di Go MCP registry.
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

**API Go saat ini:** `/api/tools`, `/api/tools/:name`,
`/api/tools/sections/:section/permission`, `/api/approvals`,
`/api/approvals/:id/approve|deny`, `/api/approvals/clear`, dan `/api/tool-calls`.
Semua memakai Bearer `TOOLSMITH_API_TOKEN`. Approval state sama seperti TypeScript
masih in-memory; tool config, permission group, dan call logs tetap tersimpan di
SQLite yang sudah ada. Custom-rule conditions divalidasi terhadap schema seluruh tool yang terdaftar.

**Batas parity:** tool catalog Go telah diperluas sebagian; daftar dan gap terkini dirinci di bawah. `/api/tool-calls` saat ini hanya mengembalikan 50 terbaru, belum ada filtering
atau pagination. Bulk settings, root-command whitelist, upstream tools, dashboard
session auth, dan seluruh admin response metadata belum dipindahkan.

### Fase 3A — port tool catalog (implementasi parsial)

**Tool yang sudah terdaftar dan memiliki handler Go:**

- Core/filesystem: `read`, `write`, `bash`, `find`, `grep`, `edit`, `fs_find`, `fs_grep`.
- Project: `project_list`, `project_context`, `project_search`, `project_summary`, `project_handoff`, `project_todo`.
- Desktop: `keyboard_type`, `keyboard_shortcut`, `mouse_move`, `mouse_click`, `mouse_scroll`, `shortcut`, `window_list`, `window_active`, `app_list`, `screenshot`.
- System: `system_info`, `hardware_info`, `capabilities`.
- Brave: `brave_container_list`, `brave_container_new_tab`.

Total: **29 tool names**. Schema dasar, exposure, permission, approval dan call logging lewat control-plane Go yang sama. `keyboard_*` dan `mouse_*` memakai ydotool sebagai backend utama Linux; wtype/xdotool hanya fallback saat ydotool tidak tersedia. Shortcut compositor dikirim sebagai key event asli, tanpa dispatcher Hyprland. Saved shortcut memakai tabel `keyboard_shortcuts` yang sudah ada dan saat dijalankan memeriksa policy `keyboard_shortcut` lagi.

Project tools memakai tabel `projects`, `project_notes`, `project_todos`, `project_activity`, dan FTS5 yang sudah ada. Tidak ada migration baru. `project_memory` belum dipindahkan karena harus menjaga Brain journal, revision/conflict, secret redaction, dan event capture, bukan sekadar CRUD `brain_memory`.

**Belum dipindahkan:**

- Seluruh browser extension tools: `browser_tab_list`, `browser_tab_new`, `browser_tab_close`, `browser_done`, `browser_tab_select`, `browser_navigate`, `browser_snapshot`, `browser_inspect_dom`, `browser_click`, `browser_handle_dialog`, `browser_upload_file`, `browser_downloads`, `browser_hover`, `browser_drag`, `browser_type`, `browser_press_key`, `browser_screenshot`, `browser_scroll`, `browser_select_option`, `browser_wait_for`, `browser_get_text`, `browser_list_credentials`, `browser_fill_credential`, `browser_wait`. Go belum memiliki extension WebSocket/client manager dan credential integration.
- Upstream MCP: dynamic tool discovery/cache, stdio/HTTP transports, auth secrets, reconnect lifecycle, dynamic prefixed tool registration, dan API management belum ada.
- `project_memory`; `skill_list`, `skill_load`; `tunnel_list`, `tunnel_start`, `tunnel_stop`, `tunnel_status`; `sudo_exec`.
- Extended tools: `glob`, `eval`, `context_notes`, `todo`, `wait`, `ast_grep`, `ast_edit`, `github`.
- `window_list`/`window_active` saat ini memakai `hyprctl`; `screenshot` memakai `grim`. Ini belum parity lintas desktop/OS. Brave tab launch sudah ada, tetapi pengelompokan tab melalui extension belum ada.
- Project tools sudah melakukan secret redaction pada summary, handoff, dan todo; tetapi belum membawa seluruh detail TypeScript: per-session folder tracking, Brain journal/capture, full skill context, automatic handoff notes, dashboard project events, dan parent/nested-repository link detection.
- `fs_grep` memakai ripgrep dengan no-follow dan output cap, tetapi belum menyamai seluruh pinned-descriptor traversal TypeScript.

**Validasi kelompok:** unit tests mencakup schema/registration, input desktop dengan executable ydotool palsu, saved-shortcut CRUD pada SQLite sementara, project CRUD/search/handoff pada database sementara, window/app/screenshot memakai executable fixture, system snapshot, grep/find/edit, dan Brave container lookup/URL validation. Pengujian input tidak mengirim event ke desktop aktif; executable ydotool fixture digunakan agar aman dan deterministik.

### Fase 4 — runtime OS, terminal, dan server collectors

**Tujuan:** port lifecycle resource dan capability host dengan ownership serta
cleanup yang benar.

Checklist:

- [ ] Port process registry, subprocess lifecycle, cancellation, timeout, output
      limits, dan shutdown.
- [ ] Port terminal PTY dan WebSocket streaming (rencana dependency PTY:
      `creack/pty`); validasi backpressure, resize, exit status, dan cleanup.
- [ ] Port desktop input per OS. Linux mengikuti keputusan satu backend ydotool
      untuk keyboard dan mouse; jangan menghidupkan kembali dispatcher compositor.
- [ ] Port screenshot, window/app discovery, dan capability OS dengan batas dukungan
      platform yang eksplisit.
- [ ] Port browser integration/proxy dan upstream MCP connection lifecycle sesuai
      kontrak extension/agent yang sudah ada.
- [ ] Port tunnel lifecycle, auth/OAuth, credentials vault, encryption, dan
      permission-sensitive APIs.
- [ ] Port Server Mode collectors: Docker, systemd, PM2, Nginx, ports, logs, serta
      resource/system information. Collector tetap on-demand dan mengikuti batas
      proses, stream, cache, dan output yang ada.
- [ ] Uji resource cleanup, disconnect, cancellation, platform behavior, serta
      batas RSS dan jumlah sesi.

**Kriteria selesai:** domain runtime yang dipindahkan memiliki parity dan regression
coverage, termasuk shutdown serta kegagalan eksternal.

### Fase 5 — CLI, release, instalasi, dan cutover

**Tujuan:** membuat Go binary dapat didistribusikan dan dikelola dengan aman.

Checklist:

- [ ] Port CLI install/update/start/stop/status/logs/uninstall dan konfigurasi.
- [ ] Implementasikan self-update dengan verifikasi SHA-256 terhadap manifest
      `SHA256SUMS`; jangan mengeksekusi artefak yang checksum-nya tidak cocok.
- [ ] Auto-detect service manager yang didukung (systemd user/system dan platform
      lain bila memang disediakan); jangan mengasumsikan systemd di semua OS.
- [ ] Tambahkan GitHub Actions cross-compile untuk target OS/arsitektur yang
      benar-benar didukung.
- [ ] Paketkan UI static, migration files, license/notice, dan resource pendukung.
- [ ] Verifikasi reproducibility, checksum, executable permission, upgrade path,
      data preservation, dan uninstall behavior.
- [ ] Jalankan parity suite terhadap implementasi TypeScript.
- [ ] Siapkan rollout bertahap, backup, rollback, dan observability.
- [ ] Cutover service hanya setelah persetujuan eksplisit; jangan restart production
      sebagai bagian otomatis dari build/test.

**Kriteria selesai:** release Go terverifikasi, upgrade/rollback terdokumentasi,
dan cutover dilakukan secara eksplisit setelah semua gate terpenuhi.

## Pemetaan modul TypeScript ke Go

Pemetaan ini adalah target penempatan tanggung jawab, bukan instruksi untuk
memindahkan semua file satu per satu. Pertahankan batas domain dan hindari membuat
abstraksi kosong.

| TypeScript saat ini | Tujuan Go yang disarankan | Fase |
|---|---|---:|
| `src/index.ts`, `src/app.ts` | `cmd/toolsmith`, `internal/app`, `internal/lifecycle` | 0–1 |
| `src/app/http.ts`, `src/app/http-session-manager.ts` | `internal/transport/http`, session manager | 1–2 |
| `src/modules/mcp/**` | `internal/mcp`, `internal/transport/stdio`, `internal/transport/http` | 1 |
| `src/modules/mcp/tools/core.ts`, `filesystem.ts`, `root.ts` | `internal/tools` + `internal/filesystem` | 1 |
| `src/modules/mcp/tools/**` (browser, computer, projects, skills, system, tunnels, upstream) | `internal/tools` adapters per domain | 1–3 |
| `src/control-plane/tools/**` | `internal/controlplane/tools` (catalog, exposure, permissions, rules) | 1–2 |
| `src/control-plane/db/**` | `internal/storage/sqlite`, migrations, query packages | 2 |
| `src/control-plane/logs/**` | `internal/controlplane/logs` | 2 |
| `src/control-plane/workspace/**` | `internal/workspace` | 1–3 |
| `src/modules/auth/**` | `internal/auth` | 2–3 |
| `src/modules/dashboard/**` | `internal/httpapi/dashboard` + domain use cases | 2–3 |
| `src/modules/approval/**` | `internal/approval` | 1–2 |
| `src/modules/terminal/**` | `internal/terminal` (PTY/WebSocket) | 3 |
| `src/modules/process/**` | `internal/process` | 3 |
| `src/modules/tunnels/**` | `internal/tunnels` | 3 |
| `src/modules/computer/**` | `internal/computer` dengan backend per OS | 3 |
| `src/modules/filesystem/**`, `src/lib/secure-filesystem.ts` | `internal/filesystem` | 1 |
| `src/modules/system/**`, `src/modules/server/**` | `internal/system`, `internal/servercollectors` | 3 |
| `src/modules/brain/**` | `internal/brain` (hub, journal, replica, SSE) | 2 |
| `src/modules/browser/**`, `src/modules/brave/**` | `internal/browser`, `internal/integrations/brave` | 3 |
| `src/modules/credentials/**`, `src/lib/encryption-key.ts` | `internal/credentials`, `internal/crypto` | 2–3 |
| `src/modules/projects/**` | `internal/projects` | 2 |
| `src/modules/skills/**` | `internal/skills` | 2 |
| `src/modules/mcp/upstream/**` | `internal/upstreammcp` | 3 |
| `src/lib/config.ts`, `config-migrate.ts` | `internal/config` | 2–4 |
| `src/lib/logger.ts`, `working-directory.ts`, `workspace-path.ts`, `command-scope.ts` | `internal/logging`, `internal/paths`, `internal/commandscope` | 1–3 |
| `src/cli.ts` | `cmd/toolsmith` subcommands / `internal/cli` | 4 |
| `src/ui/**` | Tetap SvelteKit static assets di `dist/ui/`; Go hanya menyajikannya | 0 |

## Fase browser extension Go (31 Desember 2026)

- Endpoint `GET /browser/ws` menggunakan WebSocket dan mempertahankan protokol extension TypeScript: pesan pertama `auth` dengan bearer token, `clientId`, `label`, dan `version`; balasan `auth_ok` / `auth_error`; command `command` dan jawaban `result` dikorelasikan dengan UUID.
- Autentikasi menerima `TOOLSMITH_API_TOKEN` atau OAuth access token SQLite (`oauth_tokens`) yang belum kedaluwarsa, memiliki scope `mcp:tools`, dan cocok dengan resource URL seperti verifier TypeScript.
- Browser client manager menangani beberapa extension, pemilihan client ID/label, reconnect replacement, auth timeout, command timeout, ping/pong, cancellation, disconnect cleanup, dan graceful shutdown.
- Port 24 tool yang dideklarasikan langsung di `browser.ts` plus 3 tool navigasi (`browser_back`, `browser_forward`, `browser_reload`) yang dideklarasikan melalui loop; total 27 browser tools. Schema JSON, nama method, parameter camelCase, ref normalization, timeout khusus, screenshot image content, upload restrictions, dan saved credential decrypt disediakan.
- `browser_upload_file` mempertahankan pembatasan file/workspace dan selalu memerlukan approval. Browser tools lain default always-allow seperti TypeScript. Credential disimpan tetap terenkripsi AES-256-GCM format `iv.tag.ciphertext`.
- Pengujian memakai fake WebSocket clients serta `httptest` server port ephemeral. Tidak ada perubahan pada repo `toolsmith-extension`.
- Parity yang belum lengkap: OAuth public-origin handling telah dipindahkan untuk skenario forwarded host, TLS, loopback, dan `MCP_PUBLIC_URL`, tetapi belum diuji lewat reverse proxy nyata; browser activity/dashboard event feed belum dipindahkan; exact Zod descriptions dan seluruh detail schema belum semuanya identik; MCP session lifecycle/notifications belum parity penuh. Extension protocol command transport tetap kompatibel.

## Risiko dan mitigasi

| Risiko | Dampak | Mitigasi / gate |
|---|---|---|
| Perbedaan kontrak MCP/JSON-RPC | Klien gagal initialize atau tool result berubah | Golden tests, protocol conformance, uji klien nyata |
| Permission/approval terlewati saat port | Eksekusi tool tanpa izin | Satu enforcement boundary; test allow/deny untuk setiap tool |
| Path traversal, symlink, TOCTOU | Akses file di luar workspace | openat2, descriptor-relative operations, race/security tests |
| SQLite driver/FTS5 tidak kompatibel | Search atau database gagal | FTS5 dan migrasi diuji dengan modernc pada database sementara; tetap perlu fixture salinan DB versi lama, concurrency dan crash-recovery tests |
| Salinan migrasi Go berbeda dari TypeScript | Go dan Bun mencatat versi/hash migrasi berbeda | File SQL dan journal saat ini disalin byte-identik; setiap migrasi mendatang wajib disinkronkan dan diuji hash/timestamp |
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
# Existing TypeScript baseline
bun run typecheck
bun test
bun run build

# Go backend
cd backend-go
gofmt -w ./cmd ./internal
go test ./...
go vet ./...

# Build artifacts from repository root
make build-ui
make build-go
make build-migration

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
- Parity yang masih tertunda: tidak ada HTTP API CRUD/reconnect eksplisit untuk upstream server di Go; perubahan konfigurasi terdeteksi saat `tools/list` atau pemanggilan tool, sedangkan perubahan tool list eksternal membutuhkan reconnect/config change. Server-initiated MCP requests/notifications (sampling, roots, `tools/list_changed`) dan persistent GET SSE stream belum didukung. Schema nested JSON Schema diteruskan ke klien, tetapi validasi Go belum setara penuh dengan Zod. `ast_grep`/`ast_edit` sekarang memakai secure descriptor-relative file walk, membaca file tanpa mengikuti symlink, memproses AST per file, dan menulis rewrite melalui atomic write; bahasa dideteksi dari ekstensi. `eval`/`github` belum memakai seluruh command-scope dan managed-process group behavior. Tunnel lifecycle belum menunggu URL ready atau stop completion seperti TypeScript. `project_memory` sudah menulis brain journal event termasuk pending replica, tetapi belum mencakup similar-entry suggestions dan seluruh metadata/activity parity. `sudo_exec` belum mendukung semua aturan command-scope OS dan managed process group behavior.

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
- Still not fully at TypeScript parity: terminal API does not yet persist sessions across backend restarts; no server-side shell history or per-user session ownership beyond bearer auth; systemd user-scope availability depends on the service account's user manager; sudo-password based privileged actions are not ported (system services/Nginx actions require Go process root); PM2/systemd metrics and event-driven log streaming are less complete than TS; firewall rule mutation is intentionally not exposed; certificate discovery currently reads Nginx and Let's Encrypt paths but does not parse every distro-specific certificate store; process CPU sampling is an approximation based on `/proc` ticks; Docker `DOCKER_HOST` supports Unix and HTTP/TCP but not SSH/TLS credential contexts; Nginx parser handles common server directives but is not a full Nginx grammar; live event-watch POST remains on existing dashboard-event fallback/polling behavior.
