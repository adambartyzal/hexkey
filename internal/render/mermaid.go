package render

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"sync"

	"github.com/f1sherb0y/mermaid-go"
	_ "github.com/f1sherb0y/mermaid-go/diagrams"
	"github.com/f1sherb0y/mermaid-go/scene"
	"github.com/f1sherb0y/mermaid-go/text"
)

// MermaidRenderer renders Mermaid diagrams to SVG purely in Go with caching.
type MermaidRenderer struct {
	fonts *text.Fonts
	mu    sync.RWMutex
	cache map[string]string
}

// NewMermaidRenderer creates a MermaidRenderer using embedded Go fonts so the
// application stays a self-contained single binary.
func NewMermaidRenderer() (*MermaidRenderer, error) {
	fonts := text.NewFonts()
	fontEntries := []struct {
		name string
		data []byte
	}{
		{"sans-serif", fontNotoRegular},
		{"Noto Sans", fontNotoRegular},
		{"trebuchet ms", fontNotoRegular},
		{"verdana", fontNotoRegular},
		{"arial", fontNotoRegular},
		{"helvetica", fontNotoRegular},
		{"sans-serif-bold", fontNotoBold},
		{"sans-serif-italic", fontNotoItalic},
		{"monospace", fontNotoMono},
	}
	for _, f := range fontEntries {
		if err := fonts.Add(f.name, f.data); err != nil {
			return nil, fmt.Errorf("register font %s: %w", f.name, err)
		}
	}
	fonts.Fallback("sans-serif", "monospace")

	return &MermaidRenderer{
		fonts: fonts,
		cache: make(map[string]string),
	}, nil
}

// RenderScene renders a Mermaid diagram source to a vector Scene (for PDF drawing).
func (m *MermaidRenderer) RenderScene(src, theme string) (*scene.Scene, error) {
	mermaidTheme := "default"
	if theme == "dark" {
		mermaidTheme = "dark"
	}

	key := cacheKey(src, mermaidTheme)
	id := "mermaid-" + key[:12]
	opts := mermaid.Options{
		Fonts: m.fonts,
		ID:    id,
		Config: map[string]any{
			"theme":  mermaidTheme,
			"layout": "elk",
			"flowchart": map[string]any{
				"defaultRenderer": "elk",
				"curve":           "stepAfter",
			},
		},
	}

	sc, err := mermaid.Render(src, opts)
	if err != nil {
		opts.Config = map[string]any{
			"theme": mermaidTheme,
		}
		sc, err = mermaid.Render(src, opts)
		if err != nil {
			return nil, err
		}
	}
	return sc, nil
}

// RenderSVG renders a Mermaid diagram source to an SVG string.
// theme should be "light" or "dark". Uses the ELK orthogonal layout by default
// (with automatic fallback to Mermaid's default layout if needed).
func (m *MermaidRenderer) RenderSVG(src, theme string) (string, error) {
	mermaidTheme := "default"
	if theme == "dark" {
		mermaidTheme = "dark"
	}

	key := cacheKey(src, mermaidTheme)
	m.mu.RLock()
	if cached, ok := m.cache[key]; ok {
		m.mu.RUnlock()
		return cached, nil
	}
	m.mu.RUnlock()

	sc, err := m.RenderScene(src, theme)
	if err != nil {
		return "", err
	}

	svg := sc.SVG()
	m.mu.Lock()
	m.cache[key] = svg
	m.mu.Unlock()
	return svg, nil
}

func cacheKey(src, theme string) string {
	h := sha256.New()
	h.Write([]byte(theme))
	h.Write([]byte{0})
	h.Write([]byte(src))
	return hex.EncodeToString(h.Sum(nil))
}
