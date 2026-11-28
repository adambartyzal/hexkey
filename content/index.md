# Hexkey

A **zero-JavaScript**, single-binary Go web server for viewing Markdown documentation with GitHub-style rendering, server-side Mermaid diagrams, and standardized A4 PDF export.

## Example

- [Potato Pancakes — Sample Manual](template) *(demonstrates headings, TOC links, tables, images, GitHub alerts, Mermaid diagrams, and A4 PDF export)*

## Features

- **Single static binary** — compiled with `CGO_ENABLED=0`; all templates, CSS, icons, embedded Noto Sans fonts, Mermaid engine, and PDF/SVG renderers are baked in. Zero external runtime dependencies.
- **Strictly zero JavaScript** — pure server-rendered HTML, CSS, and SVG.
- **GitHub-flavored Markdown** — tables, task lists, blockquotes, code blocks, inline HTML images, Unicode heading anchors, and GitHub Alerts (`[!NOTE]`, `[!TIP]`, `[!IMPORTANT]`, `[!WARNING]`, `[!CAUTION]`).
- **Day & Night mode** — toggled via the icon button in the top-right header (cookie-backed, no JS).
- **Server-side Mermaid diagrams** — rendered purely in Go using `mermaid-go` with orthogonal ELK routing by default.
- **Server-side A4 PDF export** — click the PDF icon button in the top-right header of any document for a standardized A4 PDF with cover page, 25 mm margins, bottom-center page numbers, and clickable TOC links.

## CLI Flags

| Flag | Default | Description |
| :--- | :--- | :--- |
| `-dir` | `./content` | Path to the Markdown content directory |
| `-port` | `8080` | HTTP server port |
| `-name` | `Hexkey` | Brand name shown in the top-left header and browser title |
| `-logo` | *(none)* | Optional path to a PNG/JPEG logo displayed on the PDF cover page |

```bash
./hexkey -dir ./content -port 8080 -name "My Docs" -logo ./logo.png
```
