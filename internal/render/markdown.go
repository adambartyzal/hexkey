package render

import (
	"bytes"
	"fmt"
	"html"
	"strings"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/extension"
	"github.com/yuin/goldmark/parser"
	"github.com/yuin/goldmark/renderer"
	gmhtml "github.com/yuin/goldmark/renderer/html"
	"github.com/yuin/goldmark/util"
)

// MarkdownRenderer converts Markdown to GitHub-style HTML with server-side Mermaid SVGs.
type MarkdownRenderer struct {
	mermaid *MermaidRenderer
}

// NewMarkdownRenderer initializes a MarkdownRenderer with its Mermaid backend.
func NewMarkdownRenderer() (*MarkdownRenderer, error) {
	m, err := NewMermaidRenderer()
	if err != nil {
		return nil, err
	}
	return &MarkdownRenderer{mermaid: m}, nil
}

// Render converts Markdown source into HTML for the requested theme ("light" or "dark").
func (r *MarkdownRenderer) Render(src []byte, theme string) ([]byte, error) {
	if theme != "dark" {
		theme = "light"
	}

	md := goldmark.New(
		goldmark.WithExtensions(extension.GFM),
		goldmark.WithParserOptions(
			parser.WithAutoHeadingID(),
		),
		goldmark.WithRendererOptions(
			gmhtml.WithUnsafe(),
			renderer.WithNodeRenderers(
				util.Prioritized(&mermaidCodeBlockRenderer{
					mermaid: r.mermaid,
					theme:   theme,
				}, 100),
			),
		),
	)

	ctx := parser.NewContext(parser.WithIDs(newGitHubIDs()))
	var buf bytes.Buffer
	if err := md.Convert(src, &buf, parser.WithContext(ctx)); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// ExtractFirstHeading returns the text of the first H1 heading if present.
func ExtractFirstHeading(src []byte) string {
	for _, line := range strings.Split(string(src), "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "# ") {
			title := strings.TrimSpace(strings.TrimPrefix(trimmed, "# "))
			// Strip trailing HTML comments like "<!-- omit in toc -->"
			if idx := strings.Index(title, "<!--"); idx >= 0 {
				title = strings.TrimSpace(title[:idx])
			}
			return title
		}
	}
	return ""
}

type mermaidCodeBlockRenderer struct {
	mermaid *MermaidRenderer
	theme   string
}

func (r *mermaidCodeBlockRenderer) RegisterFuncs(reg renderer.NodeRendererFuncRegisterer) {
	reg.Register(ast.KindFencedCodeBlock, r.renderFencedCodeBlock)
}

func (r *mermaidCodeBlockRenderer) renderFencedCodeBlock(
	w util.BufWriter,
	source []byte,
	node ast.Node,
	entering bool,
) (ast.WalkStatus, error) {
	n := node.(*ast.FencedCodeBlock)
	lang := strings.ToLower(strings.TrimSpace(string(n.Language(source))))

	if lang != "mermaid" {
		if entering {
			if lang != "" {
				fmt.Fprintf(w, `<pre><code class="language-%s">`, html.EscapeString(lang))
			} else {
				_, _ = w.WriteString("<pre><code>")
			}
			lines := n.Lines()
			for i := 0; i < lines.Len(); i++ {
				line := lines.At(i)
				_, _ = w.WriteString(html.EscapeString(string(line.Value(source))))
			}
		} else {
			_, _ = w.WriteString("</code></pre>\n")
		}
		return ast.WalkContinue, nil
	}

	if !entering {
		return ast.WalkContinue, nil
	}

	var codeBuf bytes.Buffer
	lines := n.Lines()
	for i := 0; i < lines.Len(); i++ {
		line := lines.At(i)
		codeBuf.Write(line.Value(source))
	}
	diagramSrc := strings.TrimSpace(codeBuf.String())

	if r.theme == "dark" {
		darkSVG, darkErr := r.mermaid.RenderSVG(diagramSrc, "dark")
		lightSVG, lightErr := r.mermaid.RenderSVG(diagramSrc, "light")
		if darkErr == nil && lightErr == nil {
			_, _ = w.WriteString(`<div class="mermaid-diagram mermaid-screen">`)
			_, _ = w.WriteString(darkSVG)
			_, _ = w.WriteString("</div>\n")
			_, _ = w.WriteString(`<div class="mermaid-diagram mermaid-print-only">`)
			_, _ = w.WriteString(lightSVG)
			_, _ = w.WriteString("</div>\n")
			return ast.WalkContinue, nil
		}
		if darkErr != nil {
			writeMermaidError(w, diagramSrc, darkErr)
			return ast.WalkContinue, nil
		}
	}

	svg, err := r.mermaid.RenderSVG(diagramSrc, "light")
	if err != nil {
		writeMermaidError(w, diagramSrc, err)
		return ast.WalkContinue, nil
	}

	_, _ = w.WriteString(`<div class="mermaid-diagram">`)
	_, _ = w.WriteString(svg)
	_, _ = w.WriteString("</div>\n")
	return ast.WalkContinue, nil
}

func writeMermaidError(w util.BufWriter, src string, err error) {
	fmt.Fprintf(
		w,
		`<div class="mermaid-error"><p><strong>Mermaid error:</strong> %s</p><pre><code>%s</code></pre></div>`+"\n",
		html.EscapeString(err.Error()),
		html.EscapeString(src),
	)
}
