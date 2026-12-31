# Contributing to Toolsmith

## Before changing code

1. Read `README.md` for installation, configuration, tools and deployment.
2. Read `ARCHITECTURE.md` for Go runtime boundaries and trust constraints.
3. Read `DESIGN.md` for UI and API conventions.
4. Check `git status --short`; preserve existing uncommitted changes.

## Requirements and local development

- Go 1.26 or later for the backend.
- Bun 1.4 or later only when building the internal SvelteKit SPA.
- Linux for the recommended systemd deployment and host integrations. Windows/amd64 and macOS/amd64+arm64 are cross-compiled; their installer is manual-process only, and some host integrations are not implemented outside Linux.

Run the backend locally from an isolated development configuration, or use the
repository's `make dev-go` target only when its configured development port and
data directory are safe to use. Do not point local tests at production resources.

## Validation

```bash
cd backend-go
go test ./...
go vet ./...
for target in linux/amd64 linux/arm64 android/arm64 windows/amd64 darwin/arm64 darwin/amd64; do
  GOOS=${target%/*} GOARCH=${target#*/} CGO_ENABLED=0 go build -o /tmp/toolsmith-${target//\//-} ./cmd/toolsmith
done
cd ..
make build-go
make build-ui # only when UI source or UI dependencies changed
```

The Go backend is the only server implementation. The root `package.json` and
`bun.lock` contain dependencies for the internal static UI build only; they do
not define a Bun backend, runtime, CLI or test suite.

Add or update Go tests for tool registration, policy evaluation, authentication,
API validation, persistence and lifecycle behavior. Integration checks requiring
a live browser extension, privileged host configuration, cloudflared or external
OAuth client must be identified explicitly rather than represented as unit-tested.

## Runtime and API conventions

- Keep tool exposure, permission and approval enforcement on the server.
- Keep `GET /api/tools` authoritative for Toolsmith Console; do not create a
  second dashboard-side catalog.
- Require internal Bearer authentication for protected control APIs.
- Keep OAuth client authorization distinct from Toolsmith Console browser auth.
- Treat system commands, filesystem paths, remote MCP input and browser sessions
  as untrusted.
- Preserve config and on-disk data compatibility unless a migration is explicitly
  designed, tested and approved.

## Persistence and migrations

- Persist durable control-plane state in SQLite.
- Add versioned SQL migrations for schema changes and test upgrade paths against
  temporary databases.
- Do not rely on manually editing deployed databases.
- Document configuration keys in `config.example.yml` and `README.md`.
- Keep real credentials and secrets out of Git.

## Host operations and security

- Keep root-command allowlists narrow and match exact arguments.
- Never add shell interpolation, command chaining or wildcard behavior to
  privileged rules without a deliberate security design and tests.
- Keep tunnel targets constrained to loopback HTTP(S) URLs.
- Do not run privileged operations or deploy/restart services as part of routine
  validation unless explicitly required and authorized.

## Documentation

Update `README.md`, `ARCHITECTURE.md`, `DESIGN.md` and this guide when behavior
or conventions change. Keep documentation aligned with the Go implementation,
including known parity limitations and deployment-specific differences.
