# Hexkey

A **zero-JavaScript**, single-binary Go web server for viewing Markdown documentation with GitHub-style rendering, server-side Mermaid diagrams, and standardized A4 PDF export.

## Features

- **Single static binary** — compiled with `CGO_ENABLED=0`; all templates, CSS, icons, embedded Noto Sans fonts, Mermaid engine, and PDF/SVG renderers are baked in. Zero external runtime dependencies.
- **Strictly zero JavaScript** — pure server-rendered HTML, CSS, and SVG.
- **GitHub-flavored Markdown** — tables, task lists, blockquotes, code blocks, inline HTML images, Unicode/Czech heading anchors, and GitHub Alerts (`[!NOTE]`, `[!TIP]`, `[!IMPORTANT]`, `[!WARNING]`, `[!CAUTION]`).
- **Day & Night mode** — toggled via a cookie-backed icon button (no JS).
- **Server-side Mermaid diagrams** — rendered purely in Go using `mermaid-go` with orthogonal ELK routing by default.
- **Server-side A4 PDF export** — consistent PDF output across all browsers with a centered cover page, 25 mm margins, bottom-center page numbers, clickable table-of-contents links, Mermaid diagrams, Inkscape SVG support, and smart table/heading pagination.

## Quick Start

### Build

```bash
CGO_ENABLED=0 go build -ldflags="-s -w" -o hexkey .
```

### Run

Place your Markdown files and assets in a `content/` folder (with `content/index.md` as the home page):

```text
content/
├── index.md
├── Manual.md
└── images/
    └── diagram.png
```

Then start the server:

```bash
./hexkey
```

Open `http://localhost:8080` in your browser.

### CLI Flags

| Flag | Default | Description |
| :--- | :--- | :--- |
| `-dir` | `./content` | Path to the Markdown content directory |
| `-port` | `8080` | HTTP server port |
| `-name` | `Hexkey` | Brand name shown in the top-left header and browser title |
| `-logo` | *(none)* | Optional path to a PNG/JPEG logo displayed on the PDF cover page |

Example:

```bash
./hexkey -dir ./content -port 8080 -name "My Docs" -logo ./content/images/logo.png
```

### Links & PDF Export

- Internal wiki-style links without `.md` (e.g. `[Guide](My-Guide)`) automatically resolve to `My-Guide.md`.
- Every document page includes a PDF icon button in the top-right header (`/pdf/<document>`).

## Development

Run tests:

```bash
go test ./...
```

## License

This project is licensed under the **GNU Affero General Public License v3.0 (AGPL-3.0)** — see the [LICENSE](LICENSE) file for details.

Under AGPL-3.0, anyone who distributes modified versions or runs a modified version as a network/web service must make the corresponding source code available under the same license.

Embedded **Noto Sans** and **Noto Sans Mono** fonts are licensed under the SIL Open Font License 1.1.
