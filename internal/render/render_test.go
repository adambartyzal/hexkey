package render

import (
	"strings"
	"testing"
)

func TestMarkdownHeadingIDsCzech(t *testing.T) {
	r, err := NewMarkdownRenderer()
	if err != nil {
		t.Fatalf("NewMarkdownRenderer: %v", err)
	}

	src := []byte("# 1. Předpříprava\n\n## 1.1. Co budeme potřebovat\n\n# 1. Proč a jak?\n")
	out, err := r.Render(src, "light")
	if err != nil {
		t.Fatalf("Render: %v", err)
	}
	html := string(out)

	for _, want := range []string{
		`id="1-předpříprava"`,
		`id="11-co-budeme-potřebovat"`,
		`id="1-proč-a-jak"`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("expected %s in rendered HTML:\n%s", want, html)
		}
	}
}

func TestMarkdownInlineHTMLAndGFM(t *testing.T) {
	r, err := NewMarkdownRenderer()
	if err != nil {
		t.Fatalf("NewMarkdownRenderer: %v", err)
	}

	src := []byte("**A** | **B**\n--- | ---\n1 | 2\n\n<img width=\"500\" src=\"./images/test.jpg\">\n")
	out, err := r.Render(src, "light")
	if err != nil {
		t.Fatalf("Render: %v", err)
	}
	html := string(out)

	if !strings.Contains(html, "<table>") {
		t.Errorf("expected GFM table in HTML:\n%s", html)
	}
	if !strings.Contains(html, `<img width="500" src="./images/test.jpg">`) {
		t.Errorf("expected raw <img> tag preserved in HTML:\n%s", html)
	}
}

func TestMermaidRenderLightAndDark(t *testing.T) {
	r, err := NewMarkdownRenderer()
	if err != nil {
		t.Fatalf("NewMarkdownRenderer: %v", err)
	}

	src := []byte("```mermaid\nflowchart LR\n    A[Start] --> B[Krok 1]\n    B --> C[Konec]\n```\n")

	lightHTML, err := r.Render(src, "light")
	if err != nil {
		t.Fatalf("Render light: %v", err)
	}
	if !strings.Contains(string(lightHTML), "<svg") {
		t.Fatalf("expected SVG in light mode output:\n%s", lightHTML)
	}
	if strings.Contains(string(lightHTML), "<script") {
		t.Fatalf("output must not contain any script tag")
	}

	darkHTML, err := r.Render(src, "dark")
	if err != nil {
		t.Fatalf("Render dark: %v", err)
	}
	if !strings.Contains(string(darkHTML), "<svg") {
		t.Fatalf("expected SVG in dark mode output:\n%s", darkHTML)
	}
}

func TestExtractFirstHeading(t *testing.T) {
	src := []byte("# Freebike manuals\n\n## CZ\n")
	if got := ExtractFirstHeading(src); got != "Freebike manuals" {
		t.Errorf("got %q, want %q", got, "Freebike manuals")
	}

	srcWithComment := []byte("# Obsah <!-- omit in toc -->\n")
	if got := ExtractFirstHeading(srcWithComment); got != "Obsah" {
		t.Errorf("got %q, want %q", got, "Obsah")
	}
}

func TestGitHubAlertsHTML(t *testing.T) {
	r, err := NewMarkdownRenderer()
	if err != nil {
		t.Fatalf("NewMarkdownRenderer: %v", err)
	}

	src := []byte("> [!IMPORTANT]\n> Pouze pro servis.\n\n> [!WARNING] Nebezpečné napětí.\n")
	out, err := r.Render(src, "light")
	if err != nil {
		t.Fatalf("Render: %v", err)
	}
	html := string(out)
	for _, want := range []string{
		`class="markdown-alert markdown-alert-important"`,
		`Important</p>`,
		`Pouze pro servis.`,
		`class="markdown-alert markdown-alert-warning"`,
		`Warning</p>`,
		`Nebezpečné napětí.`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("expected %q in alert HTML:\n%s", want, html)
		}
	}
}
