# Hexkey

A **zero-JavaScript**, single-binary Go web server for viewing Markdown documentation with GitHub-style rendering, server-side Mermaid diagrams, standardized A4 PDF export, optional SQLite user/permission management, and pure-Go Git repository sync.

## Features

- **Single static binary** — compiled with `CGO_ENABLED=0`; all templates, CSS, icons, embedded Noto Sans fonts, SQLite driver, `go-git`, Mermaid engine, and PDF/SVG renderers are baked in. Zero external runtime dependencies.
- **Strictly zero JavaScript** — pure server-rendered HTML, CSS, and SVG.
- **GitHub-flavored Markdown** — tables, task lists, blockquotes, code blocks, inline HTML images, Unicode heading anchors, and GitHub Alerts (`[!NOTE]`, `[!TIP]`, `[!IMPORTANT]`, `[!WARNING]`, `[!CAUTION]`).
- **Day & Night mode** — toggled via the icon button in the header (cookie-backed, no JS).
- **Server-side Mermaid diagrams** — rendered purely in Go using `mermaid-go` with orthogonal ELK routing by default.
- **Server-side A4 PDF export** — consistent PDF output across all browsers with a centered cover page (plus optional uploaded logo), 25 mm margins, bottom-center page numbers, clickable TOC links, Mermaid diagrams, Inkscape SVG support, and smart table/heading pagination.
- **Optional Auth, Roles & Admin UI (`-db`)** —
  - Three roles: **Admin** (full access + `/admin`), **Viewer** (read-only access to all docs), and **User** (read-only access only to assigned docs and their referenced images).
  - Self-service first-login password setup (`/setup`) and one-click admin password reset.
  - Built-in **Git Repository Sync** (shallow clone/pull via pure-Go `go-git`, HTTPS + optional token or local path).
  - Live **Site Name** and **PDF Cover Logo** settings persisted in SQLite.

## Quick Start

### Build

```bash
CGO_ENABLED=0 go build -ldflags="-s -w" -o hexkey .
```

### Run (Open Mode — No Login)

Place your Markdown files and assets in `content/` (with `content/index.md` as the home page):

```bash
./hexkey
```

### Run (Multi-User Mode with SQLite)

1. Create the initial admin account:

   ```bash
   ./hexkey -db ./hexkey.db -create-admin admin:secretpass
   ```

2. Start the server:

   ```bash
   ./hexkey -db ./hexkey.db -dir ./content -port 8080
   ```

3. Open `http://localhost:8080`, sign in as `admin`, and open `/admin` (gear icon) to configure the site name, PDF cover logo, Git repository sync, users, roles, and per-user document access.

### CLI Flags

| Flag | Default | Description |
| :--- | :--- | :--- |
| `-dir` | `./content` | Path to the Markdown content directory |
| `-port` | `8080` | HTTP server port |
| `-name` | `Hexkey` | Default brand name (can be overridden in `/admin` when `-db` is used) |
| `-db` | *(none)* | Optional SQLite database path; enables login, roles, permissions, and `/admin` |
| `-create-admin` | *(none)* | Create or update an admin account as `username:password` (requires `-db`) and exit |

## Development

Run tests:

```bash
go test ./...
```

## License

This project is licensed under the **GNU Affero General Public License v3.0 (AGPL-3.0)** — see the [LICENSE](LICENSE) file for details.

Embedded **Noto Sans** and **Noto Sans Mono** fonts are licensed under the SIL Open Font License 1.1.
