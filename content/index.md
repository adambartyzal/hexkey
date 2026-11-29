# Hexkey

A **zero-JavaScript**, single-binary Go web server for viewing Markdown documentation with GitHub-style rendering, server-side Mermaid diagrams, standardized A4 PDF export, and optional multi-user access control.

## Example

- [Potato Pancakes — Sample Manual](template) *(demonstrates headings, TOC links, tables, images, GitHub alerts, Mermaid diagrams, and A4 PDF export)*

## Features

- **Single static binary** — compiled with `CGO_ENABLED=0`; all templates, CSS, icons, embedded Noto Sans fonts, SQLite, `go-git`, Mermaid engine, and PDF/SVG renderers are baked in.
- **Strictly zero JavaScript** — pure server-rendered HTML, CSS, and SVG.
- **GitHub-flavored Markdown** — tables, task lists, blockquotes, code blocks, inline HTML images, Unicode heading anchors, and GitHub Alerts (`[!NOTE]`, `[!TIP]`, `[!IMPORTANT]`, `[!WARNING]`, `[!CAUTION]`).
- **Day & Night mode** — toggled via the icon button in the top-right header.
- **Server-side Mermaid diagrams** — rendered purely in Go with orthogonal ELK routing.
- **Server-side A4 PDF export** — click the PDF icon button in the top-right header of any document.
- **Optional Multi-User Auth (`-db`)** — Admin, Viewer, and restricted User roles, self-service password setup (`/setup`), per-user document & image isolation, and built-in Git repository sync.

## CLI Flags

| Flag | Default | Description |
| :--- | :--- | :--- |
| `-dir` | `./content` | Path to the Markdown content directory |
| `-port` | `8080` | HTTP server port |
| `-name` | `Hexkey` | Default brand name (overridable in `/admin` with `-db`) |
| `-db` | *(none)* | Optional SQLite database path; enables login and `/admin` |
| `-create-admin` | *(none)* | Create or update an admin account as `username:password` (requires `-db`) |
