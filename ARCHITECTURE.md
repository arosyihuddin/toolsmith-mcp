# Toolsmith Code Architecture

Backend Toolsmith menggunakan Go sebagai satu-satunya server/runtime. `src/ui/`
berisi SvelteKit SPA internal yang dibangun terpisah menjadi static assets di
`dist/ui/`; binary Go menyajikan hasil build tersebut. UI bukan backend dan tidak
memiliki sumber otorisasi sendiri.

## Struktur repository

```text
toolsmith-mcp/
├── backend-go/
│   ├── cmd/toolsmith/             # executable dan CLI entrypoint
│   └── internal/
│       ├── app/                   # composition root dan lifecycle
│       ├── mcp/                   # MCP protocol, registry dan tool handlers
│       ├── httpserver/            # HTTP API, auth wiring, static UI
│       ├── controlplane/          # policy, exposure, approval
│       ├── database/              # SQLite store dan SQL migrations
│       ├── terminal/              # PTY, owner-scoped persistent sessions dan WebSocket I/O
│       ├── brain/                 # pairing, journal exchange dan conflict resolution
│       ├── browser/               # extension WebSocket protocol
│       ├── servermode/            # host/server collectors
│       └── cli/                   # install, update, rollback dan service control
├── src/ui/                        # internal SvelteKit static SPA only
├── scripts/                       # Go build, ydotool build, Go release packaging
├── docs/
├── config.example.yml
├── backend-go/go.mod
└── package.json                   # UI build dependencies only
```

## Prinsip implementasi

1. Kelompokkan kode berdasarkan domain dan tanggung jawab.
2. Backend adalah batas keamanan. UI hanya klien; permission, exposure dan
   approval selalu ditegakkan di server.
3. Perlakukan path, command, URL, session ID, metadata klien dan data eksternal
   sebagai input tidak tepercaya.
4. Setiap proses eksternal dan resource berumur panjang harus memiliki pemilik,
   timeout, cancellation, output bounds dan cleanup.
5. Jangan mengklaim eksekusi shell sebagai sandbox.
6. Hindari abstraksi yang tidak memiliki kebutuhan nyata.
7. Pertahankan kontrak MCP/API, konfigurasi, data tersimpan dan kompatibilitas
   deployment kecuali perubahan migrasi telah direncanakan secara eksplisit.
8. Hapus dead code setelah memeriksa referensi, dynamic registration, runtime
   wiring dan tests.

## Batas komponen

| Komponen | Tanggung jawab |
| --- | --- |
| `cmd/toolsmith` | Entrypoint server dan CLI |
| `internal/app` | Composition root, startup dan shutdown |
| `internal/mcp` | MCP JSON-RPC, tool registry, schema dan dispatch |
| `internal/httpserver` | HTTP routing, authentication, API dan static SPA |
| `internal/controlplane` | Exposure, permission, custom rules dan approval |
| `internal/database` | SQLite persistence dan SQL migrations |
| `internal/terminal` | PTY lifecycle, SQLite session history, owner scoping, resize dan WebSocket I/O |
| `internal/brain` | Hub/replica pairing, one-time invitation, journal replication dan conflict resolution |
| `internal/browser` | Extension authentication, command routing dan lifecycle |
| `internal/servermode` | On-demand host/service collectors |
| `internal/cli` | Per-user installation, update and rollback; systemd user service on Linux, manual-process install on Windows/macOS |
| `src/ui` | Setup, login, OAuth authorization and administration SPA |

## Security and lifecycle

- Tool calls must pass server-side exposure, permission, custom-rule and approval
  enforcement before side effects.
- Compare bearer API tokens in constant time. OAuth access tokens must be hashed,
  typed, unexpired, scoped and bound to the exact MCP resource URL.
- Use descriptor-relative filesystem operations and reject symlink traversal for
  security-sensitive paths.
- Bound request sizes, output, concurrency, session lifetime and external command
  duration.
- Clean up PTYs, WebSockets, subprocesses and temporary resources on timeout,
  disconnect, cancellation and shutdown. Terminal history is persisted in SQLite;
  a live OS process is not resurrected after backend restart.
- Persist admin OAuth sessions as hashed token + expiry in the TypeScript-compatible
  `toolsmith_admin_sessions` SQLite schema.
- Brain pairing uses one-time expiring invitations, per-replica credentials,
  append-only revision journals and explicit conflict resolution. API access stays
  bearer-authenticated; replication endpoints use replica credentials.
- Never use production databases, credentials, ports or services in tests.

## Validation

```sh
cd backend-go
gofmt -w ./cmd ./internal
go test ./...
go vet ./...
cd ..
make build-go
make build-ui # when internal UI changes
make build-migration
git diff --check
```

The UI package manifest and Bun lockfile build the SvelteKit static SPA. The
Go backend remains the server runtime; the `eval` tool launches a bundled Bun
runtime for JavaScript execution. Release installers place Bun beside the Go
binary, while Android uses the Termux Bun package. Known protocol and feature
parity limitations are documented in
`docs/go-migration.md`.
