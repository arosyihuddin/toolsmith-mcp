<p align="center">
  <img src="src/ui/static/favicon.svg" width="88" height="88" alt="Toolsmith logo">
</p>

<h1 align="center">Toolsmith</h1>

<p align="center">
  One MCP server on your own computer for all your AI agents.<br>
  Files, terminal, browser, desktop and shared project notes, with you deciding what each agent may do.
</p>

<p align="center">
  <a href="https://github.com/arosyihuddin/toolsmith-mcp/releases/latest"><img src="https://img.shields.io/github/v/release/arosyihuddin/toolsmith-mcp?label=release" alt="Latest release"></a>
  <a href="LICENSE"><img src="https://img.shields.io/badge/license-Apache--2.0-blue" alt="License: Apache-2.0"></a>
  <img src="https://img.shields.io/badge/platform-Linux-informational" alt="Platform: Linux">
</p>

<p align="center">
  <a href="#quick-start">Quick start</a> ·
  <a href="#connect-your-ai-agent">Connect an agent</a> ·
  <a href="#faq-and-troubleshooting">FAQ</a> ·
  <a href="https://github.com/arosyihuddin/toolsmith-console">Console</a> ·
  <a href="https://github.com/arosyihuddin/toolsmith-extension">Extension</a> ·
  <a href="https://github.com/arosyihuddin/toolsmith-mobile">Mobile app</a>
</p>

---

## What is Toolsmith?

AI assistants such as Claude, Codex or Cursor can talk to "tools" through a standard called **MCP** (Model Context Protocol). Toolsmith is an MCP server you install on your own Linux computer. Once an agent is connected, it can:

- read and edit files in your workspace, search them, and run commands in a terminal;
- control your real browser (open tabs, click, type, take screenshots) through the [Toolsmith Extension](https://github.com/arosyihuddin/toolsmith-extension);
- see the desktop, list windows and take screenshots;
- type, press shortcuts and control the mouse ([setup](docs/desktop-input.md));
- keep **shared project notes** (summary, handoff, todos, decisions) so that the next agent, or the next chat, picks up where the last one stopped;
- use **skills** you install once, for every agent;
- sign in to websites from an encrypted account vault **without ever seeing the password**.

You stay in charge: every tool can be set to **always allow**, **ask first** or **block**. Requests that need your approval wait in the dashboard, in [Toolsmith Console](https://github.com/arosyihuddin/toolsmith-console), or on your phone with [Toolsmith Mobile](https://github.com/arosyihuddin/toolsmith-mobile).

<p align="center">
  <img src="docs/images/admin-overview.png" alt="Toolsmith built-in dashboard: pending approvals, MCP endpoint and API token" width="860">
</p>

### How the pieces fit together

| Part | What it is | Do I need it? |
| --- | --- | --- |
| **Toolsmith MCP** (this repository) | The server on your computer. It runs the tools and includes a small dashboard. | Yes |
| [Toolsmith Console](https://github.com/arosyihuddin/toolsmith-console) | A full web dashboard for one or more Toolsmith computers: approvals, tools, projects, files, editor, terminal, remote desktop. | Optional |
| [Toolsmith Extension](https://github.com/arosyihuddin/toolsmith-extension) | A Chrome extension that lets agents drive your browser, and lets web chats such as Gemini use Toolsmith tools. | Optional |
| [Toolsmith Mobile](https://github.com/arosyihuddin/toolsmith-mobile) | Android and iPhone app: approve requests, browse files and use the terminal from your phone. | Optional |

## Quick start

The recommended, fully managed installation is on Linux with systemd (Ubuntu, Debian, Fedora, Arch and most others), plus `curl`, `git`, and `tar`. You do **not** need root or `sudo`. Android is supported through Termux on arm64, using `termux-services` for background startup. The Go release also includes Windows x64 and macOS Intel/Apple Silicon binaries; their CLI can install, update, roll back and uninstall without systemd, but it does not register an always-on service yet. Start the server manually on those platforms. Some host integrations remain Linux-only: native desktop input is not ported to Windows/macOS, secure filesystem operations are currently Linux-only, and interactive PTY terminals are not implemented on Windows.

### 1. Install

Open a terminal and paste:

```sh
curl -fsSL https://raw.githubusercontent.com/arosyihuddin/toolsmith-mcp/main/install.sh | bash
```

**Android / Termux (arm64):** in the Termux app, paste this one-liner (stable is the default):

```sh
curl -fsSL https://raw.githubusercontent.com/arosyihuddin/toolsmith-mcp/main/install-termux.sh | bash
```

To install the latest nightly instead, use either `curl -fsSL https://raw.githubusercontent.com/arosyihuddin/toolsmith-mcp/main/install-termux.sh | bash -s -- nightly` or use `curl -fsSL https://raw.githubusercontent.com/arosyihuddin/toolsmith-mcp/main/install-termux.sh | TOOLSMITH_CHANNEL=nightly bash`. The installer installs the required Termux packages (`curl`, `tar`, `coreutils`, and `termux-services`), downloads the Android arm64 release from GitHub, verifies it against `SHA256SUMS`, and installs the verified local bundle. Toolsmith uses Termux packages for Bun and GitHub CLI when needed. The service is managed by `termux-services`; run `toolsmith status` after installation. This path has been tested with a simulated Termux environment, not on a physical Android device.

On a first install, the CLI prints the setup URL, setup token, and MCP endpoint. Save the token before closing the terminal. An update or reinstall that finds an existing config never prints its token.


On Linux, Toolsmith is now running in the background and starts again after a reboot. Everything it stores lives in `~/.toolsmith/` in your home folder.

**Windows and macOS:** download and extract the matching `windows_amd64` or `darwin_amd64` / `darwin_arm64` release archive from GitHub Releases, then run `toolsmith.exe install` in PowerShell (Windows) or `./toolsmith install` in Terminal (macOS); the CLI downloads and checksum-verifies the latest stable release before installing. The installer preserves config/data and installs the binary plus UI, but does not create a background service. Start `~/.toolsmith/bin/toolsmith-go.exe` (Windows) or `~/.toolsmith/bin/toolsmith-go` (macOS) manually. On Windows, add `~/.toolsmith/bin` to your user PATH yourself if you want a short command name.

> If your shell says `toolsmith: command not found`, open a new terminal, or run the `source ...` line the installer printed. The command lives in `~/.local/bin`.

### 2. Create your administrator account

1. Open the setup address in your browser.
2. Paste the setup token.
3. Pick a username and a password (at least 8 characters).
4. Leave **Public URL** empty unless you already have an HTTPS address for this computer.

<p align="center">
  <img src="docs/images/setup.png" alt="Initial setup page: setup token, username and password" width="720">
</p>

Toolsmith generates an **API token** for you. You will find it on the dashboard under **API token → Show**. Treat it like a password: anyone with the token can use your tools.

Need to retrieve the current token later? Run `toolsmith token`. To replace it, run `toolsmith token --rotate`; a running service is restarted, and existing connectors must be set up again with the new token.

### 3. Connect your AI agent

See [Connect your AI agent](#connect-your-ai-agent) below. Once connected, ask your agent something like *"show me the system info"*. You can watch the call appear in the dashboard.

### 4. Decide what agents may do

Open **Tool permissions** (Izin tool) in the dashboard. Each tool, or a whole category, can be:

- **Always allow**: runs straight away;
- **Ask first**: waits until you approve it in the dashboard, console or mobile app;
- **Block**: the agent cannot use it.

Read-only tools (system info, reading files) are allowed by default. Tools that change things, such as running shell commands, ask first.

<p align="center">
  <img src="docs/images/admin-tools.png" alt="Tool permissions grouped by category" width="860">
</p>

## Connect your AI agent

Use the MCP endpoint from the installer and the API token from the dashboard. In the examples below, replace `YOUR_API_TOKEN` with your token.

**Claude Code**

```sh
claude mcp add --transport http toolsmith http://127.0.0.1:48765/mcp \
  --header "Authorization: Bearer YOUR_API_TOKEN"
```

**Codex** (`~/.codex/config.toml`)

```toml
[mcp_servers.toolsmith]
url = "http://127.0.0.1:48765/mcp"
bearer_token_env_var = "TOOLSMITH_API_TOKEN"
```

Then start Codex with `TOOLSMITH_API_TOKEN=YOUR_API_TOKEN` set in your environment.

**Cursor and other clients that read an `mcpServers` JSON file**

```json
{
  "mcpServers": {
    "toolsmith": {
      "url": "http://127.0.0.1:48765/mcp",
      "headers": { "Authorization": "Bearer YOUR_API_TOKEN" }
    }
  }
}
```

**Clients that sign in with OAuth** (for example custom connectors in Claude on the web) need a public HTTPS address for your computer. Set it as **Public URL** during setup, or later in `~/.toolsmith/config/config.yml` (`oauth.public_url`), then add `https://your-address/mcp` in the client. The client opens Toolsmith's login page and you approve it there. The Toolsmith Extension connects the same way.

## Everyday commands

```sh
toolsmith status          # is it running? which version?
toolsmith logs            # recent log lines
toolsmith restart         # restart the background service
toolsmith install 0.13.7  # install an exact release (v prefix is optional)
toolsmith install v0.13.8-nightly.9  # install an exact nightly/prerelease
# On an existing install, the versioned install command upgrades or downgrades.
toolsmith update          # install the latest stable release
toolsmith update --nightly  # install the latest valid GitHub prerelease/nightly
toolsmith version
toolsmith token            # show the current API/setup token
toolsmith token --rotate  # replace token; existing connectors must be set up again
toolsmith reset-password  # forgot the admin password
toolsmith uninstall       # remove the program, keep your data
toolsmith uninstall --purge  # remove the program and everything in ~/.toolsmith
```

## What you can do

**Projects shared by all agents.** When an agent works in a folder, it can read the project's summary, the last handoff, open todos and lasting decisions with `project_context`, and leave notes for the next agent with `project_handoff`, `project_todo` and `project_memory`. Text that looks like a token or secret key is masked before it is stored.

<p align="center">
  <img src="docs/images/admin-projects.png" alt="Projects list in the built-in dashboard" width="860">
</p>

**A bigger dashboard.** [Toolsmith Console](https://github.com/arosyihuddin/toolsmith-console) adds a file browser, a code editor, terminals, logs, tunnels, remote desktop and several computers in one place.

<p align="center">
  <img src="docs/images/console-overview.png" alt="Toolsmith Console overview with a pending approval" width="860">
</p>

**Your browser.** With the [Toolsmith Extension](https://github.com/arosyihuddin/toolsmith-extension) and browser control turned on, agents can open tabs, read pages, click, type, upload workspace files and take screenshots in your own Chrome. Tabs the agent uses get a glowing frame and you can take one over at any time.

**Website sign-ins without sharing passwords.** Save accounts under **Browser accounts** (Akun browser). The agent asks for an account by name and the extension types it in, only on the domains you allowed and only over HTTPS. The password is stored encrypted and never reaches the model.

**More:** skills (`skill_list`, `skill_load`), other MCP servers behind Toolsmith (Upstream MCP), Cloudflare Quick Tunnels, remote desktop through TailRemote, and an allowlist for `sudo` commands.

## FAQ and troubleshooting

**Is it safe?** Toolsmith only does what you allow, but shell commands are **not a sandbox**: an allowed command runs with your user's rights. Keep risky tools on *Ask first*, keep the API token private, and use HTTPS when you open Toolsmith to the internet.

**Can I reach it from my phone or another computer?** By default Toolsmith only listens on `127.0.0.1`. The easiest safe way is [Tailscale](https://tailscale.com): install it on both devices and run `tailscale serve --bg 48765` on the computer, then use `https://<computer-name>.<tailnet>.ts.net`. Alternatively set `server.host: 0.0.0.0` in `~/.toolsmith/config/config.yml`, restart, and protect the port with a firewall.

**The agent says "unauthorized".** The token is wrong or missing. Copy it again from the dashboard (API token → Show). Make sure the header is `Authorization: Bearer <token>`.

**A tool call hangs.** It is probably waiting for your approval. Open the dashboard, console or mobile app and approve or deny it.

**I forgot my admin password.** Run `toolsmith reset-password` on the computer. Your API token stays the same.

**Does Toolsmith keep running after I log out?** On Linux it is a systemd *user* service. To keep it running without being logged in, enable lingering once: `loginctl enable-linger $USER`. Windows and macOS currently require a manually running process; automatic service registration is not implemented there.

---

## Reference

### Overview

- Runtime: Go backend plus bundled Bun 1.4.0 for JavaScript `eval`, ast-grep 0.51.4 for structural search/edit, and GitHub CLI 2.108.0 for GitHub tools. The internal SvelteKit console is a separately built static SPA. Desktop releases install these binaries automatically; Termux installs Bun and `gh` from Termux packages, while `ast-grep` is attempted from configured Termux repositories and remains unavailable if that package is absent.
- MCP transport: HTTP endpoint at `/mcp`; see `docs/go-migration.md` for transport limitations.
- Authentication: Bearer API token and OAuth 2.0 authorization-code flow with PKCE for supported remote MCP clients.
- Persistence: local SQLite database with versioned SQL migrations.
- Tool calls are governed by server-side exposure, permission, custom-rule and approval policies.

### Installation details

Toolsmith installs per user. It stores its application, configuration, data, logs and workspace under `~/.toolsmith/`. Linux manages `toolsmith.service` through `systemctl --user`; Windows and macOS install the same app/config/data layout without registering a service, so the server must be started manually. The generated configuration is `~/.toolsmith/config/config.yml`; the SQLite data lives in `~/.toolsmith/data/`.

From a clone of this repository you can also install with:

    make install

Initial Setup can be opened through localhost, a LAN address or a public HTTPS domain or reverse proxy. For direct LAN access configure `server.host: 0.0.0.0` and restrict the port with your firewall. Keep the setup token private and use HTTPS when setting up over an untrusted network.

`toolsmith install VERSION` installs an exact GitHub Release tag (for example `0.13.7` or `v0.13.8-nightly.9`); the `v` prefix is optional. When Toolsmith is already installed, this command upgrades or downgrades it to that version. Exact prerelease/nightly tags are supported. `toolsmith install` without a version still installs the latest stable release, and `toolsmith update` installs the latest stable release; `toolsmith update --nightly` selects the newest valid GitHub prerelease/nightly release (not the moving `main` branch). Unknown update flags are rejected. All downloaded archives are verified against `SHA256SUMS` before any installed files are replaced; config and user data are preserved. `toolsmith rollback` restores the previous installed release. `toolsmith version` and `toolsmith status` show the installed version, channel and source commit.

### MCP connection

Default Streamable HTTP endpoint: `http://127.0.0.1:48765/mcp`.

Choose the transport with `MCP_TRANSPORT=http|stdio|both`. Configure the listener with `MCP_HTTP_HOST`, `MCP_HTTP_PORT` and `MCP_HTTP_PATH`.

### Configuration

Development runs read `config.yml` from the repository root. Installed deployments use `~/.toolsmith/config/config.yml`. Set `TOOLSMITH_CONFIG` to override either path. Environment variables override YAML values. Keep `config.yml` private; it is excluded from Git.

| Variable | Purpose |
| --- | --- |
| `TOOLSMITH_API_TOKEN` | Bearer token for the HTTP API and MCP. |
| `TOOLSMITH_DEFAULT_CWD` | Default workspace. |
| `TOOLSMITH_DATA_DIR` | Database directory. |
| `TOOLSMITH_ENCRYPTION_KEY` | Config `security.encryption_key`. Stable secret of at least 32 characters that encrypts every stored secret: the sudo password, upstream MCP secrets and browser credentials. Keep it unchanged while encrypted data exists. The old name `TOOLSMITH_SUDO_ENCRYPTION_KEY` / `sudo_encryption_key` is still read. |
| `TOOLSMITH_TERMINAL_ROOT` | Start folder of interactive terminals and root for relative terminal paths (default: home, `~`). |
| `TOOLSMITH_BROWSER_COMMAND_TIMEOUT_MS` | Browser command timeout in milliseconds; default 30000. |
| `MCP_PUBLIC_URL` | Public HTTPS origin for OAuth discovery and callbacks; set during Initial Setup or in config.yml. Unset disables remote OAuth. |
| `LOG_LEVEL` | Log level; default `info`. |

The administrator account is created in Initial Setup; its password is stored as a scrypt hash.

Example configuration (`config.example.yml`):

    server:
      transport: http
      host: 127.0.0.1
      port: 48765
      path: /mcp
    security:
      api_token: replace-with-a-random-secret
      encryption_key: replace-with-a-stable-secret-of-32-chars-or-more
    logging:
      level: info
      # directory: ~/.toolsmith/logs

Do not commit tokens, OAuth credentials, sudo passwords or encryption keys. Changing the encryption key makes previously encrypted secrets unreadable.

### Reset administrator password

    toolsmith reset-password

Run it on the Linux account that owns the installation. It prompts for the new password without echoing it, requires at least 8 characters, updates the stored hash and signs out all administrator browser sessions. It does not change the API token or existing OAuth tokens, and needs neither a restart nor sudo.

### Tool catalog and policy

`GET /api/tools` is the source of truth used by Toolsmith Console. The catalog includes filesystem and workspace tools, desktop automation, system diagnostics, root-command execution and tunnel management. Exposure, permissions, custom rules and approvals are enforced by the server, not by the UI. Root-command allow rules match exact commands and arguments; the seeded shutdown and reboot examples stay disabled by default.

A configured working directory is a default cwd, not a filesystem or process sandbox. Treat tool arguments, paths, URLs, browser state and client metadata as untrusted.

### Browser control

The `browser_*` tools control the user's real browser through the Toolsmith Extension. The extension connects to `GET /browser/ws` and authenticates with its OAuth access token or the API token in the first WebSocket message. Commands cover listing, creating and selecting tabs, navigation, page snapshots (including shadow DOM and iframes, whose refs look like `f7:e12`), bounded read-only DOM inspection (`browser_inspect_dom`) for element attributes and ancestor markup, clicking with any mouse button or as a double click, hover, drag and drop, typing, key presses, screenshots, answering `alert`/`confirm`/`prompt` (`browser_handle_dialog`; by default confirms are dismissed and prompts cancelled), following popups (`opened` in action results, `browser_wait_for` with `newTab`), uploading workspace files (`browser_upload_file`), listing downloads (`browser_downloads`) and bounded waits.

`browser_upload_file` always asks for approval, whatever the permission settings say (only Blocked goes further). It reads regular files inside the workspace only, refuses secrets (`.env*`, SSH keys, `*.pem`, `.git`, Toolsmith data, databases), sends at most 10 files of 10 MB each and 25 MB in all, and requires `expectedHost`, which the approval shows and the extension checks against the page that receives the files. These features need Toolsmith Extension 0.6.0 or newer. With several extensions connected, a `client` selector picks one; otherwise the most recently connected extension is used. Browser tools follow the same exposure, permission, approval and logging policy as other tools.

### Project context and Brain

Agents share one context per project folder: `project_context` (read everything), `project_summary`, `project_handoff`, `project_todo`, and `project_memory` for lasting decisions and knowledge.

Brain can also sync a project between Toolsmith runtimes. One runtime is the hub; another joins as a replica with a one-time invitation (10 minutes) and its own credential, then both exchange changes to the chosen categories (summary, handoff, todo, decision, knowledge). Hubs answer on `POST /brain/v1/*`, which accepts only replica credentials, never the API token; replicas reach hubs over HTTPS only. Every change is journaled, so conflicts can be resolved and a replica can be restored from its hub. The console manages this under Projects → Memory and Sync (`/api/projects/<id>/brain/*`).

### Toolsmith Console

The full dashboard lives in the separate [toolsmith-console](https://github.com/arosyihuddin/toolsmith-console) project and uses the authenticated `/api/*` endpoints. Update and test both repositories when API contracts change.

## Development

Requirements: Go 1.26+ and Linux for host integrations. Bun 1.4+ is needed on development machines to rebuild the internal SvelteKit SPA; desktop release archives include Bun, ast-grep 0.51.4, and GitHub CLI 2.108.0. Android uses Termux packages for Bun and `gh`; `ast-grep` depends on package availability in the configured Termux repositories.

Build and test the Go backend:

```sh
cd backend-go
go test ./...
go vet ./...
cd ..
make build-go
```

Build the internal UI when its source changes:

```sh
bun install --frozen-lockfile
make build-ui
```

Build both artifacts with `make build-migration`. The Go server serves the static output from `dist/ui/`; JavaScript `eval` runs through the bundled Bun executable (Node is not required). Integration tests must use isolated temporary databases, credentials and loopback ports, never production resources.

See [ARCHITECTURE.md](ARCHITECTURE.md) for Go runtime boundaries and [docs/go-migration.md](docs/go-migration.md) for known parity limitations. Keep changes local until tests, builds and diff review pass. Deployment is a separate, explicit step.

## Third-party programs

Toolsmith works with these programs when they are installed on the same machine. They are separate projects, are not bundled with Toolsmith, and keep their own licenses:

| Program | Used for | License |
| --- | --- | --- |
| [TailRemote](https://github.com/LewisOrton/tailremote) 2.5.1 or newer | Remote Desktop: Toolsmith runs its CLI and proxies its own viewer, unchanged. Older releases are reported as unsupported. | AGPL-3.0 |
| [cloudflared](https://github.com/cloudflare/cloudflared) | Cloudflare Quick Tunnels | Apache-2.0 |

## License

Toolsmith is licensed under the [Apache License 2.0](LICENSE). See [NOTICE](NOTICE).
