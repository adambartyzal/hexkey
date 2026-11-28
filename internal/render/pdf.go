package render

import (
	"bytes"
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/base64"
	"encoding/hex"
	"encoding/xml"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	_ "image/gif"
	_ "image/jpeg"
	"image/png"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"

	"codeberg.org/go-pdf/fpdf"
	resvg "github.com/kanrichan/resvg-go"
	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/extension"
	extast "github.com/yuin/goldmark/extension/ast"
	"github.com/yuin/goldmark/parser"
	"github.com/yuin/goldmark/text"
	xdraw "golang.org/x/image/draw"
)

//go:embed assets/logo.png
var coverLogoPNG []byte

//go:embed assets/fonts/NotoSans-Regular.ttf
var fontNotoRegular []byte

//go:embed assets/fonts/NotoSans-Bold.ttf
var fontNotoBold []byte

//go:embed assets/fonts/NotoSans-Italic.ttf
var fontNotoItalic []byte

//go:embed assets/fonts/NotoSans-BoldItalic.ttf
var fontNotoBoldItalic []byte

//go:embed assets/fonts/NotoSansMono-Regular.ttf
var fontNotoMono []byte

const (
	pdfPageW      = 210.0 // A4 width in mm
	pdfPageH      = 297.0 // A4 height in mm
	pdfMargin     = 25.0  // Word default 25 mm margins on all 4 sides
	pdfContentW   = pdfPageW - 2*pdfMargin
	pdfMaxImgW    = pdfContentW * 0.80 // 80% of content width = 128 mm
	pdfMaxImgH    = 95.0               // ~32% of A4 height so 2 images + text fit comfortably on one page
	pdfBodyFontPt = 10.5
	pdfBodyLineH  = 5.4
)

// PDFRenderer converts Markdown directly into a standardized A4 PDF using fpdf,
// with a centered title cover page, 25 mm margins, bottom-center page numbers,
// crisp UTF-8 typography, GFM tables/lists/code, images, browser-grade SVG via resvg,
// and vector Mermaid diagrams.
type PDFRenderer struct {
	md       *MarkdownRenderer
	svgMu    sync.Mutex
	resvgCtx *resvg.Context
	resvgRen *resvg.Renderer
	svgCache map[string]cachedPNG
}

type cachedPNG struct {
	data []byte
	w, h int
}

// NewPDFRenderer creates a PDFRenderer backed by MarkdownRenderer's Mermaid engine
// and an embedded pure-Go WASM resvg renderer for Inkscape/CAD SVGs.
func NewPDFRenderer(md *MarkdownRenderer) (*PDFRenderer, error) {
	rctx, err := resvg.NewContext(context.Background())
	if err != nil {
		return nil, fmt.Errorf("init resvg context: %w", err)
	}
	ren, err := rctx.NewRenderer()
	if err != nil {
		_ = rctx.Close()
		return nil, fmt.Errorf("init resvg renderer: %w", err)
	}
	for _, f := range [][]byte{fontNotoRegular, fontNotoBold, fontNotoItalic, fontNotoBoldItalic, fontNotoMono} {
		_ = ren.LoadFontData(f)
	}
	_ = ren.SetFontFamily("Noto Sans")
	_ = ren.SetDpi(144)

	return &PDFRenderer{
		md:       md,
		resvgCtx: rctx,
		resvgRen: ren,
		svgCache: make(map[string]cachedPNG),
	}, nil
}

// Close releases the resvg WASM runtime resources.
func (p *PDFRenderer) Close() error {
	p.svgMu.Lock()
	defer p.svgMu.Unlock()
	if p.resvgRen != nil {
		_ = p.resvgRen.Close()
		p.resvgRen = nil
	}
	if p.resvgCtx != nil {
		err := p.resvgCtx.Close()
		p.resvgCtx = nil
		return err
	}
	return nil
}

var (
	reBase64DataURI = regexp.MustCompile(`(data:image/[a-zA-Z0-9.+-]+;base64,)([^"']+)`)
	reSVGFontFamily = regexp.MustCompile(`font-family="[^"]*"`)
)

func cleanSVGForResvg(svgBytes []byte) []byte {
	out := reBase64DataURI.ReplaceAllFunc(svgBytes, func(match []byte) []byte {
		sub := reBase64DataURI.FindSubmatch(match)
		if len(sub) < 3 {
			return match
		}
		prefix := sub[1]
		payload := string(sub[2])
		payload = strings.ReplaceAll(payload, "&#10;", "")
		payload = strings.ReplaceAll(payload, "&#13;", "")
		payload = strings.ReplaceAll(payload, "\n", "")
		payload = strings.ReplaceAll(payload, "\r", "")
		payload = strings.ReplaceAll(payload, " ", "")
		payload = strings.ReplaceAll(payload, "\t", "")
		res := make([]byte, 0, len(prefix)+len(payload))
		res = append(res, prefix...)
		res = append(res, payload...)
		return res
	})
	// Map SVG font-family attributes to our embedded "Noto Sans" so resvg always finds a matching font.
	out = reSVGFontFamily.ReplaceAll(out, []byte(`font-family="Noto Sans"`))
	return out
}

func (p *PDFRenderer) rasterizeSVG(svgBytes []byte, resourcesDir string) ([]byte, int, int, error) {
	cleaned := cleanSVGForResvg(svgBytes)
	sum := sha256.Sum256(cleaned)
	key := hex.EncodeToString(sum[:])

	p.svgMu.Lock()
	defer p.svgMu.Unlock()

	if c, ok := p.svgCache[key]; ok {
		return c.data, c.w, c.h, nil
	}
	if p.resvgRen == nil {
		return nil, 0, 0, fmt.Errorf("resvg renderer closed")
	}
	if resourcesDir != "" {
		_ = p.resvgRen.SetResourcesDir(resourcesDir)
	}
	pngData, err := p.resvgRen.Render(cleaned)
	if err != nil {
		return nil, 0, 0, err
	}

	// Composite any visible embedded <image data:...> rasters underneath resvg's vector layer,
	// since resvg-go's WASM build does not decode embedded raster <image> elements.
	if embedded := extractVisibleSVGImages(cleaned); len(embedded) > 0 {
		if composited, err := compositeSVGWithRasters(pngData, embedded); err == nil {
			pngData = composited
		}
	}

	cfg, _, err := image.DecodeConfig(bytes.NewReader(pngData))
	if err != nil || cfg.Width <= 0 || cfg.Height <= 0 {
		return nil, 0, 0, fmt.Errorf("decode rendered svg png: %w", err)
	}
	p.svgCache[key] = cachedPNG{data: pngData, w: cfg.Width, h: cfg.Height}
	return pngData, cfg.Width, cfg.Height, nil
}

type svgEmbeddedImage struct {
	x, y, w, h float64
	rawBytes   []byte
}

func extractVisibleSVGImages(svgBytes []byte) []svgEmbeddedImage {
	dec := xml.NewDecoder(bytes.NewReader(svgBytes))
	var hiddenStack []bool
	var out []svgEmbeddedImage

	isHidden := func(attrs []xml.Attr) bool {
		for _, a := range attrs {
			if a.Name.Local == "display" && strings.TrimSpace(a.Value) == "none" {
				return true
			}
			if a.Name.Local == "style" {
				s := strings.ReplaceAll(strings.ToLower(a.Value), " ", "")
				if strings.Contains(s, "display:none") {
					return true
				}
			}
		}
		return false
	}

	anyHidden := func() bool {
		for _, h := range hiddenStack {
			if h {
				return true
			}
		}
		return false
	}

	for {
		tok, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			break
		}
		switch el := tok.(type) {
		case xml.StartElement:
			hiddenStack = append(hiddenStack, isHidden(el.Attr))
			if el.Name.Local == "image" && !anyHidden() {
				var img svgEmbeddedImage
				var href string
				for _, a := range el.Attr {
					switch a.Name.Local {
					case "x":
						img.x = parseSVGFloat(a.Value)
					case "y":
						img.y = parseSVGFloat(a.Value)
					case "width":
						img.w = parseSVGFloat(a.Value)
					case "height":
						img.h = parseSVGFloat(a.Value)
					case "href":
						href = a.Value
					}
				}
				if idx := strings.Index(href, ";base64,"); idx >= 0 && strings.HasPrefix(href, "data:image/") {
					b64 := href[idx+len(";base64,"):]
					if decoded, err := base64.StdEncoding.DecodeString(b64); err == nil {
						img.rawBytes = decoded
						out = append(out, img)
					}
				}
			}
		case xml.EndElement:
			if len(hiddenStack) > 0 {
				hiddenStack = hiddenStack[:len(hiddenStack)-1]
			}
		}
	}
	return out
}

func parseSVGFloat(s string) float64 {
	s = strings.TrimSpace(s)
	s = strings.TrimSuffix(s, "px")
	v, _ := strconv.ParseFloat(s, 64)
	return v
}

func compositeSVGWithRasters(vecPNG []byte, rasters []svgEmbeddedImage) ([]byte, error) {
	vecImg, err := png.Decode(bytes.NewReader(vecPNG))
	if err != nil {
		return nil, err
	}
	bounds := vecImg.Bounds()
	canvas := image.NewRGBA(bounds)
	draw.Draw(canvas, bounds, image.NewUniform(color.White), image.Point{}, draw.Src)

	for _, r := range rasters {
		srcImg, _, err := image.Decode(bytes.NewReader(r.rawBytes))
		if err != nil {
			continue
		}
		w := int(r.w)
		h := int(r.h)
		if w <= 0 {
			w = bounds.Dx()
		}
		if h <= 0 {
			h = bounds.Dy()
		}
		dstRect := image.Rect(int(r.x), int(r.y), int(r.x)+w, int(r.y)+h)
		xdraw.BiLinear.Scale(canvas, dstRect, srcImg, srcImg.Bounds(), draw.Over, nil)
	}

	draw.Draw(canvas, bounds, vecImg, bounds.Min, draw.Over)

	var buf bytes.Buffer
	if err := png.Encode(&buf, canvas); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// RenderPDF converts Markdown source into an A4 PDF document.
func (p *PDFRenderer) RenderPDF(title string, mdSrc []byte, baseDir string) ([]byte, error) {
	gm := goldmark.New(goldmark.WithExtensions(extension.GFM))
	docNode := gm.Parser().Parse(text.NewReader(mdSrc))

	doc := fpdf.New("P", "mm", "A4", "")
	doc.SetTitle(title, true)
	doc.SetMargins(pdfMargin, pdfMargin, pdfMargin)
	doc.SetAutoPageBreak(true, pdfMargin)

	doc.AddUTF8FontFromBytes("GoSans", "", fontNotoRegular)
	doc.AddUTF8FontFromBytes("GoSans", "B", fontNotoBold)
	doc.AddUTF8FontFromBytes("GoSans", "I", fontNotoItalic)
	doc.AddUTF8FontFromBytes("GoSans", "BI", fontNotoBoldItalic)
	doc.AddUTF8FontFromBytes("GoMono", "", fontNotoMono)

	// Bottom-center page numbering on pages 2..N (cover page 1 has no number).
	doc.SetFooterFunc(func() {
		if doc.PageNo() <= 1 {
			return
		}
		doc.SetY(-15)
		doc.SetFont("GoSans", "", 9.5)
		doc.SetTextColor(87, 96, 106)
		doc.CellFormat(0, 6, fmt.Sprintf("%d", doc.PageNo()), "", 0, "C", false, 0, "")
	})

	// Page 1: Blank A4 cover page with manual title + Freebike logo centered vertically & horizontally.
	doc.AddPage()
	doc.SetFont("GoSans", "B", 26)
	doc.SetTextColor(31, 35, 40)
	const (
		coverLineH = 12.0
		logoGap    = 10.0
		logoW      = 65.0
	)
	safeTitle := sanitizePDFText(title)
	lines := wrapUTF8(doc, safeTitle, pdfContentW)
	titleH := float64(len(lines)) * coverLineH

	var logoH float64
	if len(coverLogoPNG) > 0 {
		if cfg, _, err := image.DecodeConfig(bytes.NewReader(coverLogoPNG)); err == nil && cfg.Width > 0 && cfg.Height > 0 {
			logoH = logoW * float64(cfg.Height) / float64(cfg.Width)
		}
	}

	totalH := titleH
	if logoH > 0 {
		totalH += logoGap + logoH
	}
	startY := (pdfPageH - totalH) / 2.0

	doc.SetXY(pdfMargin, startY)
	doc.MultiCell(pdfContentW, coverLineH, safeTitle, "", "C", false)

	if logoH > 0 {
		logoOpts := fpdf.ImageOptions{ImageType: "PNG", ReadDpi: false}
		doc.RegisterImageOptionsReader("cover_logo", logoOpts, bytes.NewReader(coverLogoPNG))
		logoX := (pdfPageW - logoW) / 2.0
		logoY := startY + titleH + logoGap
		doc.ImageOptions("cover_logo", logoX, logoY, logoW, logoH, false, logoOpts, 0, "")
	}

	// Page 2+: Manual content.
	doc.AddPage()

	w := &pdfWriter{
		pdf:        p,
		doc:        doc,
		src:        mdSrc,
		baseDir:    baseDir,
		mermaid:    p.md.mermaid,
		leftEdge:   pdfMargin,
		rightEdge:  pdfPageW - pdfMargin,
		anchors:    make(map[string]int),
		headingIDs: newGitHubIDs(),
		coverTitle: strings.TrimSpace(title),
	}
	w.renderChildren(docNode)

	var out bytes.Buffer
	if err := doc.Output(&out); err != nil {
		return nil, fmt.Errorf("generate pdf: %w", err)
	}
	return out.Bytes(), nil
}

type pdfWriter struct {
	pdf          *PDFRenderer
	doc          *fpdf.Fpdf
	src          []byte
	baseDir      string
	mermaid      *MermaidRenderer
	leftEdge     float64
	rightEdge    float64
	inQuote      bool
	imgSeq       int
	anchors      map[string]int
	headingIDs   parser.IDs
	coverTitle   string
	checkedFirst bool
}

func (w *pdfWriter) getAnchorLink(slug string) int {
	key := strings.ToLower(strings.TrimSpace(slug))
	if id, ok := w.anchors[key]; ok {
		return id
	}
	id := w.doc.AddLink()
	w.anchors[key] = id
	return id
}

func (w *pdfWriter) availWidth() float64 {
	return w.rightEdge - w.leftEdge
}

func (w *pdfWriter) remainingHeight() float64 {
	return (pdfPageH - pdfMargin) - w.doc.GetY()
}

func (w *pdfWriter) setBodyFont(style string) {
	w.doc.SetFont("GoSans", style, pdfBodyFontPt)
	if w.inQuote {
		w.doc.SetTextColor(87, 96, 106)
	} else {
		w.doc.SetTextColor(31, 35, 40)
	}
}

func (w *pdfWriter) renderChildren(parent ast.Node) {
	for child := parent.FirstChild(); child != nil; child = child.NextSibling() {
		w.renderBlock(child)
	}
}

func (w *pdfWriter) renderBlock(node ast.Node) {
	switch n := node.(type) {
	case *ast.Heading:
		w.renderHeading(n)
	case *ast.Paragraph:
		w.renderParagraph(n, true)
	case *ast.TextBlock:
		w.renderParagraph(n, false)
	case *ast.List:
		w.renderList(n, 0)
	case *ast.Blockquote:
		w.renderBlockquote(n)
	case *ast.FencedCodeBlock:
		w.renderFencedCodeBlock(n)
	case *ast.CodeBlock:
		w.renderCodeBlock(n)
	case *ast.ThematicBreak:
		w.renderHR()
	case *ast.HTMLBlock:
		w.renderHTMLBlock(n)
	case *extast.Table:
		w.renderTable(n)
	default:
		w.renderChildren(node)
	}
}

func (w *pdfWriter) renderHeading(n *ast.Heading) {
	text := cleanHeadingText(w.extractPlainText(n))
	if text == "" {
		return
	}

	// If the very first H1 heading was already used as the cover page title,
	// consume it so it isn't duplicated at the top of page 2.
	if !w.checkedFirst {
		w.checkedFirst = true
		if n.Level == 1 && strings.EqualFold(text, w.coverTitle) {
			return
		}
	}

	var fontSize, lineH, spaceBefore, spaceAfter float64
	var underline bool
	switch n.Level {
	case 1:
		fontSize, lineH, spaceBefore, spaceAfter, underline = 18, 8.5, 6, 3.5, true
	case 2:
		fontSize, lineH, spaceBefore, spaceAfter, underline = 14, 7.0, 5, 3.0, true
	case 3:
		fontSize, lineH, spaceBefore, spaceAfter = 12, 6.2, 4, 2.2
	default:
		fontSize, lineH, spaceBefore, spaceAfter = 10.5, 5.5, 3, 1.8
	}

	// Avoid orphaned headings at the bottom of a page.
	if w.doc.GetY() > pdfMargin+2 {
		if w.remainingHeight() < lineH+spaceBefore+18 {
			w.doc.AddPage()
		} else {
			w.doc.Ln(spaceBefore)
		}
	}

	w.doc.SetLeftMargin(w.leftEdge)
	w.doc.SetX(w.leftEdge)

	// Register internal PDF link destination for TOC anchor links (e.g. #1-předpříprava).
	slug := string(w.headingIDs.Generate([]byte(text), ast.KindHeading))
	linkID := w.getAnchorLink(slug)
	w.doc.SetLink(linkID, w.doc.GetY(), w.doc.PageNo())

	w.doc.SetFont("GoSans", "B", fontSize)
	w.doc.SetTextColor(31, 35, 40)
	w.doc.MultiCell(w.availWidth(), lineH, sanitizePDFText(text), "", "L", false)

	if underline {
		y := w.doc.GetY() + 1.0
		w.doc.SetDrawColor(216, 222, 228)
		w.doc.SetLineWidth(0.3)
		w.doc.Line(w.leftEdge, y, w.rightEdge, y)
		w.doc.SetY(y + 0.5)
	}

	w.doc.Ln(spaceAfter)
}

func (w *pdfWriter) renderParagraph(node ast.Node, addSpacing bool) {
	// Check if paragraph contains ONLY raw HTML <img> or Markdown image(s).
	imgs := w.collectStandaloneImages(node)
	if len(imgs) > 0 {
		for _, src := range imgs {
			w.renderImage(src)
		}
		return
	}

	w.doc.SetLeftMargin(w.leftEdge)
	w.doc.SetX(w.leftEdge)
	w.setBodyFont("")

	var trailingImages []string
	w.renderInlineChildren(node, inlineStyle{}, &trailingImages)

	if w.doc.GetX() > w.leftEdge+0.1 {
		w.doc.Ln(pdfBodyLineH)
	}
	if addSpacing {
		w.doc.Ln(2.0)
	}

	for _, src := range trailingImages {
		w.renderImage(src)
	}
}

type inlineStyle struct {
	bold         bool
	italic       bool
	link         string
	internalLink int
}

func (s inlineStyle) fpdfStyle() string {
	switch {
	case s.bold && s.italic:
		return "BI"
	case s.bold:
		return "B"
	case s.italic:
		return "I"
	default:
		return ""
	}
}

func (w *pdfWriter) renderInlineChildren(parent ast.Node, st inlineStyle, trailingImages *[]string) {
	for child := parent.FirstChild(); child != nil; child = child.NextSibling() {
		switch n := child.(type) {
		case *ast.Text:
			seg := string(n.Segment.Value(w.src))
			w.writeStyledText(seg, st)
			if n.HardLineBreak() {
				w.doc.Ln(pdfBodyLineH)
				w.doc.SetX(w.leftEdge)
			} else if n.SoftLineBreak() {
				w.writeStyledText(" ", st)
			}
		case *ast.String:
			w.writeStyledText(string(n.Value), st)
		case *ast.Emphasis:
			next := st
			if n.Level == 2 {
				next.bold = true
			} else {
				next.italic = true
			}
			w.renderInlineChildren(n, next, trailingImages)
		case *extast.Strikethrough:
			w.renderInlineChildren(n, st, trailingImages)
		case *ast.CodeSpan:
			codeText := sanitizePDFText(w.extractPlainText(n))
			w.doc.SetFont("GoMono", "", 9.2)
			w.doc.SetTextColor(31, 35, 40)
			w.doc.Write(pdfBodyLineH, codeText)
			w.setBodyFont(st.fpdfStyle())
		case *ast.Link:
			next := st
			dest := string(n.Destination)
			if strings.HasPrefix(dest, "http://") || strings.HasPrefix(dest, "https://") {
				next.link = dest
			} else if strings.HasPrefix(dest, "#") {
				rawSlug := strings.TrimPrefix(dest, "#")
				if unescaped, err := url.PathUnescape(rawSlug); err == nil {
					rawSlug = unescaped
				}
				next.internalLink = w.getAnchorLink(rawSlug)
			}
			w.renderInlineChildren(n, next, trailingImages)
		case *ast.AutoLink:
			urlStr := string(n.URL(w.src))
			next := st
			if strings.HasPrefix(urlStr, "http://") || strings.HasPrefix(urlStr, "https://") {
				next.link = urlStr
			}
			w.writeStyledText(string(n.Label(w.src)), next)
		case *ast.Image:
			*trailingImages = append(*trailingImages, string(n.Destination))
		case *ast.RawHTML:
			raw := w.extractRawHTML(n)
			for _, src := range extractImgSrcs(raw) {
				*trailingImages = append(*trailingImages, src)
			}
		case *extast.TaskCheckBox:
			if n.IsChecked {
				w.writeStyledText("[x] ", st)
			} else {
				w.writeStyledText("[ ] ", st)
			}
		default:
			w.renderInlineChildren(n, st, trailingImages)
		}
	}
}

func (w *pdfWriter) writeStyledText(s string, st inlineStyle) {
	s = sanitizePDFText(s)
	if s == "" {
		return
	}
	w.doc.SetFont("GoSans", st.fpdfStyle(), pdfBodyFontPt)
	switch {
	case st.link != "":
		w.doc.SetTextColor(9, 105, 218)
		w.doc.WriteLinkString(pdfBodyLineH, s, st.link)
	case st.internalLink > 0:
		w.doc.SetTextColor(9, 105, 218)
		w.doc.WriteLinkID(pdfBodyLineH, s, st.internalLink)
	default:
		if w.inQuote {
			w.doc.SetTextColor(87, 96, 106)
		} else {
			w.doc.SetTextColor(31, 35, 40)
		}
		w.doc.Write(pdfBodyLineH, s)
	}
}

func (w *pdfWriter) renderList(list *ast.List, depth int) {
	itemNum := list.Start
	if itemNum == 0 {
		itemNum = 1
	}

	prevLeft := w.leftEdge
	indent := 6.0
	bulletX := prevLeft + 1.5
	contentLeft := prevLeft + indent

	for item := list.FirstChild(); item != nil; item = item.NextSibling() {
		li, ok := item.(*ast.ListItem)
		if !ok {
			continue
		}

		// Ensure at least one line fits before starting list item.
		if w.remainingHeight() < pdfBodyLineH+2 {
			w.doc.AddPage()
		}

		y := w.doc.GetY()
		w.setBodyFont("")
		if list.IsOrdered() {
			marker := fmt.Sprintf("%d.", itemNum)
			itemNum++
			w.doc.SetXY(bulletX, y)
			w.doc.CellFormat(indent-1.5, pdfBodyLineH, marker, "", 0, "L", false, 0, "")
		} else {
			cx := bulletX + 1.4
			cy := y + pdfBodyLineH/2.0
			w.doc.SetDrawColor(31, 35, 40)
			w.doc.SetFillColor(31, 35, 40)
			w.doc.SetLineWidth(0.28)
			if depth%2 == 0 {
				w.doc.Circle(cx, cy, 0.7, "F")
			} else {
				w.doc.Circle(cx, cy, 0.7, "D")
			}
		}

		w.leftEdge = contentLeft
		w.doc.SetLeftMargin(contentLeft)
		w.doc.SetXY(contentLeft, y)

		for child := li.FirstChild(); child != nil; child = child.NextSibling() {
			if subList, isSub := child.(*ast.List); isSub {
				w.renderList(subList, depth+1)
			} else {
				w.renderBlock(child)
			}
		}

		w.leftEdge = prevLeft
		w.doc.SetLeftMargin(prevLeft)
	}

	if depth == 0 {
		w.doc.Ln(2.0)
	}
}

func (w *pdfWriter) renderBlockquote(bq *ast.Blockquote) {
	prevLeft := w.leftEdge
	prevQuote := w.inQuote

	barX := prevLeft + 1.5
	w.leftEdge = prevLeft + 6.0
	w.inQuote = true
	w.doc.SetLeftMargin(w.leftEdge)

	startPage := w.doc.PageNo()
	startY := w.doc.GetY()

	w.renderChildren(bq)

	endPage := w.doc.PageNo()
	endY := w.doc.GetY()

	if startPage == endPage && endY > startY {
		w.doc.SetDrawColor(208, 215, 222)
		w.doc.SetLineWidth(0.9)
		w.doc.Line(barX, startY, barX, endY-1.5)
	}

	w.leftEdge = prevLeft
	w.inQuote = prevQuote
	w.doc.SetLeftMargin(prevLeft)
	w.doc.Ln(1.5)
}

func (w *pdfWriter) renderFencedCodeBlock(n *ast.FencedCodeBlock) {
	lang := strings.ToLower(strings.TrimSpace(string(n.Language(w.src))))
	var buf bytes.Buffer
	lines := n.Lines()
	for i := 0; i < lines.Len(); i++ {
		seg := lines.At(i)
		buf.Write(seg.Value(w.src))
	}
	code := strings.TrimRight(buf.String(), "\n")

	if lang == "mermaid" {
		w.renderMermaidDiagram(code)
		return
	}

	w.drawCodeBox(code)
}

func (w *pdfWriter) renderCodeBlock(n *ast.CodeBlock) {
	var buf bytes.Buffer
	lines := n.Lines()
	for i := 0; i < lines.Len(); i++ {
		seg := lines.At(i)
		buf.Write(seg.Value(w.src))
	}
	w.drawCodeBox(strings.TrimRight(buf.String(), "\n"))
}

func (w *pdfWriter) drawCodeBox(code string) {
	if code == "" {
		return
	}
	const (
		pad      = 3.0
		codePt   = 8.5
		codeLine = 4.2
	)
	w.doc.SetFont("GoMono", "", codePt)
	innerW := w.availWidth() - 2*pad

	var wrapped []string
	for _, rawLine := range strings.Split(sanitizePDFText(code), "\n") {
		if rawLine == "" {
			wrapped = append(wrapped, "")
			continue
		}
		wrapped = append(wrapped, wrapUTF8(w.doc, rawLine, innerW)...)
	}

	boxH := float64(len(wrapped))*codeLine + 2*pad
	if boxH <= (pdfPageH-2*pdfMargin) && w.remainingHeight() < boxH {
		w.doc.AddPage()
	}

	x := w.leftEdge
	y := w.doc.GetY()
	boxW := w.availWidth()

	if boxH <= w.remainingHeight() {
		w.doc.SetFillColor(246, 248, 250)
		w.doc.SetDrawColor(216, 222, 228)
		w.doc.SetLineWidth(0.25)
		w.doc.RoundedRect(x, y, boxW, boxH, 1.5, "1234", "FD")
		w.doc.SetTextColor(31, 35, 40)
		w.doc.SetXY(x+pad, y+pad)
		for _, ln := range wrapped {
			w.doc.SetX(x + pad)
			w.doc.CellFormat(innerW, codeLine, ln, "", 1, "L", false, 0, "")
		}
		w.doc.SetY(y + boxH + 3.0)
		return
	}

	// Very long code block: print line by line across pages.
	w.doc.SetTextColor(31, 35, 40)
	for _, ln := range wrapped {
		w.doc.SetX(x + pad)
		w.doc.CellFormat(innerW, codeLine, ln, "", 1, "L", false, 0, "")
	}
	w.doc.Ln(3.0)
}

func (w *pdfWriter) renderHR() {
	y := w.doc.GetY() + 2.5
	w.doc.SetDrawColor(208, 215, 222)
	w.doc.SetLineWidth(0.4)
	w.doc.Line(w.leftEdge, y, w.rightEdge, y)
	w.doc.SetY(y + 4.0)
}

func (w *pdfWriter) renderHTMLBlock(n *ast.HTMLBlock) {
	var buf bytes.Buffer
	lines := n.Lines()
	for i := 0; i < lines.Len(); i++ {
		seg := lines.At(i)
		buf.Write(seg.Value(w.src))
	}
	for _, src := range extractImgSrcs(buf.String()) {
		w.renderImage(src)
	}
}

func (w *pdfWriter) renderTable(tbl *extast.Table) {
	type tableRow struct {
		isHeader bool
		cells    []string
	}
	var rows []tableRow
	numCols := 0

	for child := tbl.FirstChild(); child != nil; child = child.NextSibling() {
		var isHeader bool
		switch child.(type) {
		case *extast.TableHeader:
			isHeader = true
		case *extast.TableRow:
			isHeader = false
		default:
			continue
		}

		var cells []string
		for cell := child.FirstChild(); cell != nil; cell = cell.NextSibling() {
			cells = append(cells, strings.TrimSpace(w.extractPlainText(cell)))
		}
		if len(cells) > numCols {
			numCols = len(cells)
		}
		rows = append(rows, tableRow{isHeader: isHeader, cells: cells})
	}
	if numCols == 0 || len(rows) == 0 {
		return
	}

	const (
		cellPadX  = 2.5
		cellPadY  = 1.8
		tablePt   = 9.5
		tableLine = 4.8
	)

	// Measure max natural width per column to distribute space proportionally.
	w.doc.SetFont("GoSans", "B", tablePt)
	colMax := make([]float64, numCols)
	for _, r := range rows {
		for i, c := range r.cells {
			cw := w.doc.GetStringWidth(c) + 2*cellPadX + 2
			if cw > colMax[i] {
				colMax[i] = cw
			}
		}
	}

	totalAvail := w.availWidth()
	sumMax := 0.0
	for _, m := range colMax {
		if m < 16 {
			m = 16
		}
		sumMax += m
	}
	colW := make([]float64, numCols)
	for i, m := range colMax {
		if m < 16 {
			m = 16
		}
		colW[i] = (m / sumMax) * totalAvail
	}

	drawRow := func(r tableRow, rowIdx int) {
		style := ""
		if r.isHeader {
			style = "B"
		}
		w.doc.SetFont("GoSans", style, tablePt)

		// Wrap each cell and find max row height.
		wrappedCells := make([][]string, numCols)
		maxLines := 1
		for i := 0; i < numCols; i++ {
			txt := ""
			if i < len(r.cells) {
				txt = sanitizePDFText(r.cells[i])
			}
			inner := colW[i] - 2*cellPadX
			if inner < 6 {
				inner = 6
			}
			lines := wrapUTF8(w.doc, txt, inner)
			if len(lines) == 0 {
				wrappedCells[i] = []string{""}
			} else {
				wrappedCells[i] = lines
			}
			if len(wrappedCells[i]) > maxLines {
				maxLines = len(wrappedCells[i])
			}
		}

		rowH := float64(maxLines)*tableLine + 2*cellPadY
		if w.remainingHeight() < rowH {
			w.doc.AddPage()
		}

		y := w.doc.GetY()
		x := w.leftEdge

		w.doc.SetDrawColor(208, 215, 222)
		w.doc.SetLineWidth(0.25)
		w.doc.SetTextColor(31, 35, 40)

		for i := 0; i < numCols; i++ {
			if r.isHeader || rowIdx%2 == 1 {
				w.doc.SetFillColor(246, 248, 250)
				w.doc.Rect(x, y, colW[i], rowH, "FD")
			} else {
				w.doc.Rect(x, y, colW[i], rowH, "D")
			}

			for li, lineTxt := range wrappedCells[i] {
				w.doc.SetXY(x+cellPadX, y+cellPadY+float64(li)*tableLine)
				w.doc.CellFormat(colW[i]-2*cellPadX, tableLine, lineTxt, "", 0, "L", false, 0, "")
			}
			x += colW[i]
		}
		w.doc.SetY(y + rowH)
	}

	for idx, r := range rows {
		drawRow(r, idx)
	}
	w.doc.Ln(3.0)
}

func (w *pdfWriter) renderImage(rawSrc string) {
	src := strings.TrimSpace(rawSrc)
	if src == "" || strings.HasPrefix(src, "http://") || strings.HasPrefix(src, "https://") {
		return
	}

	cleanRel := filepath.Clean(strings.TrimPrefix(src, "./"))
	if strings.HasPrefix(cleanRel, "..") {
		return
	}
	fullPath := filepath.Join(w.baseDir, cleanRel)

	data, err := os.ReadFile(fullPath)
	if err != nil {
		return
	}

	ext := strings.ToLower(filepath.Ext(fullPath))
	var imgType string
	var imgW, imgH int

	switch ext {
	case ".svg":
		pngData, pw, ph, err := w.pdf.rasterizeSVG(data, filepath.Dir(fullPath))
		if err != nil {
			return
		}
		data = pngData
		imgType = "PNG"
		imgW, imgH = pw, ph
	case ".png":
		cfg, _, err := image.DecodeConfig(bytes.NewReader(data))
		if err != nil || cfg.Width <= 0 || cfg.Height <= 0 {
			return
		}
		imgType = "PNG"
		imgW, imgH = cfg.Width, cfg.Height
	case ".jpg", ".jpeg":
		cfg, _, err := image.DecodeConfig(bytes.NewReader(data))
		if err != nil || cfg.Width <= 0 || cfg.Height <= 0 {
			return
		}
		imgType = "JPG"
		imgW, imgH = cfg.Width, cfg.Height
	case ".gif":
		cfg, _, err := image.DecodeConfig(bytes.NewReader(data))
		if err != nil || cfg.Width <= 0 || cfg.Height <= 0 {
			return
		}
		imgType = "GIF"
		imgW, imgH = cfg.Width, cfg.Height
	default:
		return
	}

	// Sizing rule: 80% of content width, unless taller than 40% of A4 page height.
	aspect := float64(imgH) / float64(imgW)
	drawW := pdfMaxImgW
	if drawW > w.availWidth() {
		drawW = w.availWidth()
	}
	drawH := drawW * aspect
	if drawH > pdfMaxImgH {
		drawH = pdfMaxImgH
		drawW = drawH / aspect
	}

	// Never split an image across pages.
	if w.remainingHeight() < drawH+4 {
		w.doc.AddPage()
	}

	w.imgSeq++
	imgName := fmt.Sprintf("img_%d", w.imgSeq)
	opts := fpdf.ImageOptions{ImageType: imgType, ReadDpi: false}
	w.doc.RegisterImageOptionsReader(imgName, opts, bytes.NewReader(data))

	x := w.leftEdge + (w.availWidth()-drawW)/2.0
	y := w.doc.GetY() + 1.5
	w.doc.ImageOptions(imgName, x, y, drawW, drawH, false, opts, 0, "")
	w.doc.SetY(y + drawH + 3.5)
}

// renderMermaidDiagram renders a Mermaid diagram via mermaid-go -> resvg-go PNG
// so nodes, edges, markers, and text match the web view 1:1.
func (w *pdfWriter) renderMermaidDiagram(src string) {
	if w.mermaid == nil {
		w.drawCodeBox(src)
		return
	}
	svg, err := w.mermaid.RenderSVG(src, "light")
	if err != nil || svg == "" {
		w.drawCodeBox(src)
		return
	}

	pngData, imgW, imgH, err := w.pdf.rasterizeSVG([]byte(svg), "")
	if err != nil || imgW <= 0 || imgH <= 0 {
		w.drawCodeBox(src)
		return
	}

	aspect := float64(imgH) / float64(imgW)
	maxW := w.availWidth()
	maxH := pdfPageH - 2*pdfMargin - 8.0

	drawW := maxW
	drawH := drawW * aspect
	if drawH > maxH {
		drawH = maxH
		drawW = drawH / aspect
	}

	if w.remainingHeight() < drawH+4 {
		w.doc.AddPage()
	}

	w.imgSeq++
	imgName := fmt.Sprintf("mermaid_%d", w.imgSeq)
	opts := fpdf.ImageOptions{ImageType: "PNG", ReadDpi: false}
	w.doc.RegisterImageOptionsReader(imgName, opts, bytes.NewReader(pngData))

	x := w.leftEdge + (w.availWidth()-drawW)/2.0
	y := w.doc.GetY() + 1.5
	w.doc.ImageOptions(imgName, x, y, drawW, drawH, false, opts, 0, "")
	w.doc.SetY(y + drawH + 3.5)
}

// Helpers

var reImgSrc = regexp.MustCompile(`(?i)<img\b[^>]*\bsrc\s*=\s*(?:"([^"]*)"|'([^']*)')`)

func extractImgSrcs(rawHTML string) []string {
	matches := reImgSrc.FindAllStringSubmatch(rawHTML, -1)
	var srcs []string
	for _, m := range matches {
		if len(m) >= 3 {
			if m[1] != "" {
				srcs = append(srcs, m[1])
			} else if m[2] != "" {
				srcs = append(srcs, m[2])
			}
		}
	}
	return srcs
}

func (w *pdfWriter) extractRawHTML(n *ast.RawHTML) string {
	var buf bytes.Buffer
	segs := n.Segments
	for i := 0; i < segs.Len(); i++ {
		seg := segs.At(i)
		buf.Write(seg.Value(w.src))
	}
	return buf.String()
}

func (w *pdfWriter) collectStandaloneImages(node ast.Node) []string {
	var imgs []string
	for child := node.FirstChild(); child != nil; child = child.NextSibling() {
		switch n := child.(type) {
		case *ast.Image:
			imgs = append(imgs, string(n.Destination))
		case *ast.RawHTML:
			found := extractImgSrcs(w.extractRawHTML(n))
			if len(found) == 0 {
				return nil
			}
			imgs = append(imgs, found...)
		case *ast.Text:
			if strings.TrimSpace(string(n.Segment.Value(w.src))) != "" {
				return nil
			}
		default:
			return nil
		}
	}
	return imgs
}

func (w *pdfWriter) extractPlainText(node ast.Node) string {
	var buf bytes.Buffer
	_ = ast.Walk(node, func(n ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering {
			return ast.WalkContinue, nil
		}
		switch v := n.(type) {
		case *ast.Text:
			buf.Write(v.Segment.Value(w.src))
			if v.SoftLineBreak() || v.HardLineBreak() {
				buf.WriteByte(' ')
			}
		case *ast.String:
			buf.Write(v.Value)
		}
		return ast.WalkContinue, nil
	})
	return buf.String()
}

func cleanHeadingText(s string) string {
	if idx := strings.Index(s, "<!--"); idx >= 0 {
		s = s[:idx]
	}
	return strings.TrimSpace(s)
}

// sanitizePDFText strips invalid UTF-8 bytes and non-BMP runes (> U+FFFF, e.g. 4-byte emojis)
// that cause fpdf's utf8toutf16 encoder to panic.
func sanitizePDFText(s string) string {
	if s == "" {
		return ""
	}
	var b strings.Builder
	b.Grow(len(s))
	for len(s) > 0 {
		r, size := utf8.DecodeRuneInString(s)
		s = s[size:]
		if r == utf8.RuneError && size == 1 {
			continue
		}
		if r == '\uFE0F' || r == '\u200D' {
			// Variation selector / zero-width joiner
			continue
		}
		if r > 0xFFFF {
			// Replace common 4-byte emoji with readable ASCII equivalents.
			switch r {
			case '✅':
				b.WriteString("[OK]")
			case '❌':
				b.WriteString("[X]")
			case '⚠':
				b.WriteString("[!]")
			default:
				// Omit unsupported astral-plane emoji.
			}
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

// wrapUTF8 wraps text to fit within maxW mm using rune-safe boundaries (unlike fpdf.SplitLines,
// which can slice multi-byte UTF-8 sequences in narrow table cells and crash utf8toutf16).
func wrapUTF8(doc *fpdf.Fpdf, s string, maxW float64) []string {
	s = strings.TrimRight(s, " \t")
	if s == "" {
		return []string{""}
	}
	if maxW <= 0 || doc.GetStringWidth(s) <= maxW {
		return []string{s}
	}

	var lines []string
	var cur strings.Builder

	flush := func() {
		lines = append(lines, cur.String())
		cur.Reset()
	}

	words := strings.Fields(s)
	if len(words) == 0 {
		return []string{""}
	}

	for _, word := range words {
		candidate := word
		if cur.Len() > 0 {
			candidate = cur.String() + " " + word
		}
		if doc.GetStringWidth(candidate) <= maxW {
			if cur.Len() > 0 {
				cur.WriteByte(' ')
			}
			cur.WriteString(word)
			continue
		}

		// Flush current line first if non-empty.
		if cur.Len() > 0 {
			flush()
		}

		// If the single word fits on a fresh line, put it there.
		if doc.GetStringWidth(word) <= maxW {
			cur.WriteString(word)
			continue
		}

		// Break long word cleanly on rune boundaries.
		for _, r := range word {
			next := cur.String() + string(r)
			if cur.Len() > 0 && doc.GetStringWidth(next) > maxW {
				flush()
			}
			cur.WriteRune(r)
		}
	}

	if cur.Len() > 0 {
		flush()
	}
	return lines
}
