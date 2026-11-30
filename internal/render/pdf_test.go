package render

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"testing"
)

func TestRenderPDFDocument(t *testing.T) {
	md, err := NewMarkdownRenderer()
	if err != nil {
		t.Fatalf("NewMarkdownRenderer: %v", err)
	}
	pdfR, err := NewPDFRenderer(md)
	if err != nil {
		t.Fatalf("NewPDFRenderer: %v", err)
	}
	defer pdfR.Close()

	dir := t.TempDir()
	imgDir := filepath.Join(dir, "images")
	if err := os.MkdirAll(imgDir, 0o755); err != nil {
		t.Fatalf("mkdir images: %v", err)
	}

	// Create a small PNG fixture.
	rgba := image.NewRGBA(image.Rect(0, 0, 120, 80))
	for y := 0; y < 80; y++ {
		for x := 0; x < 120; x++ {
			rgba.Set(x, y, color.RGBA{40, 120, 200, 255})
		}
	}
	var pngBuf bytes.Buffer
	if err := png.Encode(&pngBuf, rgba); err != nil {
		t.Fatalf("encode png: %v", err)
	}
	if err := os.WriteFile(filepath.Join(imgDir, "sample.png"), pngBuf.Bytes(), 0o644); err != nil {
		t.Fatalf("write png: %v", err)
	}

	src := []byte(`# Ukázkový manuál <!-- omit in toc -->

# Obsah <!-- omit in toc -->

- [1. Předpříprava](#1-předpříprava)
  - [1.1. Co budeme potřebovat](#11-co-budeme-potřebovat)

# 1. Předpříprava

## 1.1. Co budeme potřebovat

- Položka 1
  - Podpoložka A
  - Podpoložka B

**Sloupec A** | **Sloupec B**
--- | ---
Příliš žluťoučký kůň | 123

> [!WARNING]
> Nebezpečné napětí.

<img width="400" src="./images/sample.png">

` + "```mermaid\nflowchart LR\n    A[Start] --> B[Krok 1]\n    B --> C[Konec]\n```\n")

	pdfBytes, err := pdfR.RenderPDF("Ukázkový manuál", src, dir)
	if err != nil {
		t.Fatalf("RenderPDF: %v", err)
	}
	if !bytes.HasPrefix(pdfBytes, []byte("%PDF-")) {
		t.Fatalf("expected valid PDF header")
	}
	if len(pdfBytes) < 10000 {
		t.Fatalf("unexpectedly small PDF: %d bytes", len(pdfBytes))
	}
	if !bytes.Contains(pdfBytes, []byte("/Outlines")) {
		t.Fatalf("expected PDF to contain /Outlines bookmarks")
	}
}

func TestRenderPDFOutlineSkippedLevels(t *testing.T) {
	md, err := NewMarkdownRenderer()
	if err != nil {
		t.Fatalf("NewMarkdownRenderer: %v", err)
	}
	pdfR, err := NewPDFRenderer(md)
	if err != nil {
		t.Fatalf("NewPDFRenderer: %v", err)
	}
	defer pdfR.Close()

	src := []byte(`# Manuál

## Kapitola jedna

Text.

#### Hlubší podkapitola

Text.

### Prostřední podkapitola

Text.

## Kapitola dvě
`)
	pdfBytes, err := pdfR.RenderPDF("Manuál", src, t.TempDir())
	if err != nil {
		t.Fatalf("RenderPDF: %v", err)
	}
	if !bytes.Contains(pdfBytes, []byte("/Outlines")) {
		t.Fatalf("expected PDF to contain /Outlines bookmarks")
	}
}

func TestRenderPDFWithMermaid(t *testing.T) {
	md, err := NewMarkdownRenderer()
	if err != nil {
		t.Fatalf("NewMarkdownRenderer: %v", err)
	}
	pdfR, err := NewPDFRenderer(md)
	if err != nil {
		t.Fatalf("NewPDFRenderer: %v", err)
	}
	defer pdfR.Close()

	diag := "flowchart LR\n    A[Start] --> B[Krok 1]\n    B --> C[Konec]\n"
	svg, err := md.mermaid.RenderSVG(diag, "light")
	if err != nil {
		t.Fatalf("RenderSVG: %v", err)
	}
	pngBytes, w, h, err := pdfR.svg.renderPNG([]byte(svg), "")
	if err != nil {
		t.Fatalf("rasterizeSVG mermaid: %v", err)
	}
	if w <= 0 || h <= 0 || len(pngBytes) == 0 {
		t.Fatalf("unexpected empty mermaid png")
	}

	src := []byte("# Diagram\n\n```mermaid\n" + diag + "```\n")
	pdfBytes, err := pdfR.RenderPDF("Diagram test", src, t.TempDir())
	if err != nil {
		t.Fatalf("RenderPDF with mermaid: %v", err)
	}
	if !bytes.HasPrefix(pdfBytes, []byte("%PDF-")) {
		t.Fatalf("expected valid PDF header")
	}
}
