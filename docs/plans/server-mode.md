# Plan: Server Mode

Status: versi pertama selesai 2026-12-28 (belum di-commit, runtime belum di-restart). Item "Menyusul" belum dikerjakan.
Cakupan repo: `toolsmith-mcp` (runtime/collector) + `toolsmith-console` (UI). `toolsmith-mobile` nanti memakai endpoint yang sama.

## Ringkasan

Console punya dua mode, dipilih di **Settings → Umum → Mode console**, disimpan per user (profile):

- **Full** — tampilan seperti sekarang (Projects/Brain, Skills, Tools, Upstream, Credentials, Agent, dst).
- **Server** — seluruh tampilan (sidebar + halaman utama) diganti, fokus mengelola server.

Server Mode **untuk monitoring**, bukan untuk menjalankan deploy. Deploy tetap dilakukan dengan cara masing-masing; Toolsmith hanya memantau hasilnya, apa pun metodenya.
Agent **tidak** ada di Server Mode. Notifikasi/alert **belum** perlu (cukup tampilan dulu).

## Menu Server Mode

### Versi pertama
1. **Services** — daftar gabungan semua yang berjalan, dengan badge sumber:
   - Docker / Compose (container: status, restart count, CPU/RAM, port, image)
   - systemd (active/failed, uptime)
   - PM2 (status, restart, CPU/RAM)
   - Nginx (site/vhost, domain → upstream, status SSL)
   - Deteksi otomatis: sumber yang tidak ada di server (mis. tidak ada pm2) disembunyikan.
   - Detail per item: log, info restart, config ringkas.
2. **Logs** — versi ringan (lihat bagian Log tracking).
3. **Resources** — pakai ulang panel System/Storage yang sudah ada.
4. **Terminal** — modul yang sudah ada.
5. **Workspace** — file & editor (config nginx, `.env`, compose file).
6. **Port & koneksi** — port listen → proses/container pemiliknya, deteksi bentrok port.
7. **Processes & Tunnels** — modul yang sudah ada.

### Menyusul
- **Cron / timer** — cron job & systemd timer: jadwal, last run, next run, gagal/tidak.
- **SSL & domain** — sertifikat Let's Encrypt/Certbot + tanggal expired, digabung dengan vhost Nginx.
- **Disk usage** — folder/image Docker terbesar, prune image/volume tak terpakai (dengan konfirmasi).
- **Firewall** — `ufw`/`iptables`, read-only.
- **Aksi cepat per service** (restart/stop/start/reload nginx) — opsional, lewat sistem approval Toolsmith.

## Log tracking

- Satu halaman Logs gabungan: `docker logs`, `journalctl`, `pm2 logs`, file Nginx (access/error), dan file log custom yang didaftarkan user (mis. `/var/log/app/*.log`).
- Live tail (WebSocket/SSE) dengan pause/resume.
- Filter: per sumber, per level (error/warn/info, deteksi otomatis), rentang waktu, teks/regex.
- Highlight error/stack trace; baris berulang dilipat (`×42`).
- Konteks: klik error → log semua service pada waktu yang sama.
- Ringkasan access log Nginx: jumlah request, 4xx/5xx, endpoint paling error, IP teratas.
- Unduh hasil filter sebagai `.log`.
- **Versi ringan dulu**: dibaca langsung dari sumber saat dibuka, tidak disimpan/diindeks. Versi lengkap (indeks ke SQLite) dipertimbangkan nanti.

## Backend (toolsmith-mcp)

- Modul baru `src/modules/server` dengan endpoint seragam, mis. `/server/services`, `/server/services/:id/logs`, `/server/logs/stream`, `/server/ports`.
- Collector per sumber (docker, systemd, pm2, nginx) mengembalikan format yang sama:
  `{ id, source, name, status, uptime, cpu, mem, ports, restarts, meta }`.
- Deteksi kapabilitas sekali di awal (binary/socket tersedia?), di-cache.

## Anggaran resource: RSS toolsmith-mcp < 99 MB

Kondisi saat plan ditulis: runtime yang berjalan (`bun run dist/index.js`) sudah **~115 MB RSS, puncak ~139 MB**. Jadi target < 99 MB perlu penghematan dari kondisi sekarang, bukan hanya menjaga fitur baru tetap ringan.

Aturan untuk fitur Server Mode:
- **Tanpa polling di background.** Collector hanya jalan saat ada klien yang membuka halaman Server Mode; berhenti saat tidak ada subscriber.
- **On-demand + cache pendek** (mis. 2–5 detik) untuk daftar service; tidak menyimpan history metrik di memori.
- **Log di-stream, tidak di-buffer.** Baca dari pipe/file dengan batas baris (mis. 500 baris awal), ring buffer kecil per stream, batas jumlah stream aktif.
- **Docker via Unix socket** (`/var/run/docker.sock`) dengan request HTTP biasa, bukan `docker` CLI per item; tanpa SDK tambahan.
- **systemd/pm2 lewat satu perintah batch** (`systemctl list-units --output=json`, `pm2 jlist`), bukan satu proses per service.
- **Tanpa dependency baru** yang berat; parsing log/nginx ditulis sendiri.
- **Lazy-load modul**: modul `server` di-`import()` saat pertama dipakai.
- Ukur sebelum & sesudah: catat `VmRSS`/`VmHWM` idle dan saat Server Mode dibuka; jadikan bagian checklist rilis.

Langkah awal penghematan untuk kondisi sekarang (diselidiki dulu):
- Profil penggunaan memori saat idle (heap vs native), cari modul yang dimuat padahal tidak dipakai (browser, remote-desktop, ast-grep, dll) → jadikan lazy.
- Uji `BUN_JSC_forceRAMSize` / `--smol` untuk menekan heap.
- Cek cache/buffer di logs, terminal, dan dashboard yang tumbuh tanpa batas.

## Urutan kerja
1. Ukur baseline memori + cari penghematan di runtime sekarang.
2. `src/modules/server`: collector Services (docker, systemd, pm2, nginx) + Ports.
3. Logs versi ringan (stream + filter).
4. Console: opsi mode di Settings → Umum, simpan di profile.
5. Console: sidebar & halaman Server Mode (Services, Logs, Resources, Terminal, Workspace, Ports, Processes, Tunnels).
6. Item "Menyusul".

## Implementasi (2026-12-28)

Backend `toolsmith-mcp`:
- `src/modules/server/` — `docker.ts` (socket API, stats one-shot, inspect cache 60 dtk, demux log), `systemd.ts` (list + `show` batch, `--timestamp=unix` dengan fallback, scope system/user), `pm2.ts` (`pm2 jlist`), `nginx.ts` (parser config sendiri + include glob, sertifikat via X509, override `TOOLSMITH_NGINX_CONF`), `ports.ts` (`ss -tulpnH`), `logs.ts` (baca/stream, file log custom, ringkasan access log), `index.ts` (router).
- Endpoint (GET kecuali disebut): `/api/server/overview[?all=1]`, `/api/server/service?id=`, `/api/server/logs?id=&lines=&since=&until=`, `/api/server/logs/stream?id=..` (SSE, maks 6 stream × 6 service), `/api/server/ports`, `/api/server/nginx/summary?id=`, `/api/server/log-files` (GET/PUT).
- Modul di-`import()` dari `dashboard/index.ts` saat pertama dipakai.
- ID service: `docker:<id12>`, `systemd:<system|user>:<unit>`, `pm2:<pm_id>`, `nginx:server`, `nginx:site:<nama>@<port>`, `file:<path>`.
- Nilai env tidak pernah dikirim, hanya namanya.
- Test: `tests/server-mode.test.ts`.

Console `toolsmith-console`:
- Mode disimpan per instance di localStorage (`toolsmith-console-mode`), store `src/lib/stores/mode.svelte.ts`; opsi di Settings → Umum.
- Route `server-services|server-logs|server-resources|server-ports` (`/server/...`), `serverNav` + `routeInMode()` di `src/lib/routes.ts`; App mengalihkan route yang bukan milik mode aktif.
- Halaman `src/pages/Server*.svelte`, komponen `src/features/server/`, API `src/lib/api/server.ts`; grafik resource dipindah ke `features/overview/ResourceCharts.svelte` (dipakai Overview juga).
- Proxy `server/index.ts` dan `cloudflare/worker.ts`: allowlist route `/api/server/*`; stream log memakai `req.signal` supaya follower di runtime berhenti saat tab ditutup.

Hasil ukur memori (instance uji, build final): idle 58 MB; 30 sesi MCP 82 MB; 60 sesi 85 MB; pemakaian Server Mode intens +7 MB; puncak 98–100 MB hanya saat 30+ sesi dibuka dalam satu detik.
