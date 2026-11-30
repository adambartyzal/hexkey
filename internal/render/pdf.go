package render

import (
	"bytes"
	_ "embed"
	"fmt"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"unicode/utf8"

	"codeberg.org/go-pdf/fpdf"
	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/extension"
	extast "github.com/yuin/goldmark/extension/ast"
	"github.com/yuin/goldmark/parser"
	"github.com/yuin/goldmark/text"
)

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
	pdfMargin     = 25.0  // 25 mm margins on all 4 sides
	pdfContentW   = pdfPageW - 2*pdfMargin
	pdfMaxImgW    = pdfContentW * 0.80 // 80% of content width = 128 mm
	pdfMaxImgH    = 95.0               // ~32% of A4 height so 2 images + text fit per page
	pdfBodyFontPt = 10.5
	pdfBodyLineH  = 5.4
)

// PDFRenderer converts Markdown into a standardized A4 PDF with a centered cover page,
// 25 mm margins, bottom-center page numbers, Noto Sans typography, images, SVGs, and Mermaid.
type PDFRenderer struct {
	md       *MarkdownRenderer
	svg      *svgRasterizer
	logoMu   sync.RWMutex
	logoData []byte
	logoType string
}

// NewPDFRenderer creates a PDFRenderer backed by MarkdownRenderer's Mermaid engine
// and an embedded pure-Go WASM resvg rasterizer.
func NewPDFRenderer(md *MarkdownRenderer) (*PDFRenderer, error) {
	svgR, err := newSVGRasterizer()
	if err != nil {
		return nil, err
	}
	return &PDFRenderer{md: md, svg: svgR}, nil
}

// SetLogo sets (or clears when raw is empty) the cover page logo image (PNG/JPEG/GIF).
func (p *PDFRenderer) SetLogo(raw []byte) error {
	if len(raw) == 0 {
		p.logoMu.Lock()
		p.logoData = nil
		p.logoType = ""
		p.logoMu.Unlock()
		return nil
	}
	_, format, err := image.DecodeConfig(bytes.NewReader(raw))
	if err != nil {
		return fmt.Errorf("invalid logo image (expected PNG, JPEG, or GIF): %w", err)
	}
	imgType := strings.ToUpper(format)
	if imgType == "JPEG" {
		imgType = "JPG"
	}
	cp := make([]byte, len(raw))
	copy(cp, raw)

	p.logoMu.Lock()
	p.logoData = cp
	p.logoType = imgType
	p.logoMu.Unlock()
	return nil
}

func (p *PDFRenderer) getLogo() ([]byte, string) {
	p.logoMu.RLock()
	defer p.logoMu.RUnlock()
	return p.logoData, p.logoType
}

// Close releases the underlying WASM SVG rasterizer resources.
func (p *PDFRenderer) Close() error {
	if p.svg != nil {
		return p.svg.Close()
	}
	return nil
}

// RenderPDF converts Markdown source into an A4 PDF document.
func (p *PDFRenderer) RenderPDF(title string, mdSrc []byte, baseDir string) ([]byte, error) {
	gm := goldmark.New(goldmark.WithExtensions(extension.GFM))
	docNode := gm.Parser().Parse(text.NewReader(mdSrc))

	doc := fpdf.New("P", "mm", "A4", "")
	doc.SetTitle(title, true)
	doc.SetMargins(pdfMargin, pdfMargin, pdfMargin)
	doc.SetAutoPageBreak(true, pdfMargin)

	doc.AddUTF8FontFromBytes("NotoSans", "", fontNotoRegular)
	doc.AddUTF8FontFromBytes("NotoSans", "B", fontNotoBold)
	doc.AddUTF8FontFromBytes("NotoSans", "I", fontNotoItalic)
	doc.AddUTF8FontFromBytes("NotoSans", "BI", fontNotoBoldItalic)
	doc.AddUTF8FontFromBytes("NotoMono", "", fontNotoMono)

	// Bottom-center page numbering on pages 2..N (cover page 1 has no number).
	doc.SetFooterFunc(func() {
		if doc.PageNo() <= 1 {
			return
		}
		doc.SetY(-15)
		doc.SetFont("NotoSans", "", 9.5)
		doc.SetTextColor(87, 96, 106)
		doc.CellFormat(0, 6, fmt.Sprintf("%d", doc.PageNo()), "", 0, "C", false, 0, "")
	})

	logoData, logoType := p.getLogo()
	drawCoverPage(doc, title, logoData, logoType)

	// Page 2+: Manual content.
	doc.AddPage()
	w := &pdfWriter{
		svg:        p.svg,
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

func drawCoverPage(doc *fpdf.Fpdf, title string, logoData []byte, logoType string) {
	doc.AddPage()
	doc.SetFont("NotoSans", "B", 26)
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
	if len(logoData) > 0 && logoType != "" {
		if cfg, _, err := image.DecodeConfig(bytes.NewReader(logoData)); err == nil && cfg.Width > 0 && cfg.Height > 0 {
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
		logoOpts := fpdf.ImageOptions{ImageType: logoType, ReadDpi: false}
		doc.RegisterImageOptionsReader("cover_logo", logoOpts, bytes.NewReader(logoData))
		doc.ImageOptions("cover_logo", (pdfPageW-logoW)/2.0, startY+titleH+logoGap, logoW, logoH, false, logoOpts, 0, "")
	}
}

type pdfWriter struct {
	svg           *svgRasterizer
	doc           *fpdf.Fpdf
	src           []byte
	baseDir       string
	mermaid       *MermaidRenderer
	leftEdge      float64
	rightEdge     float64
	inQuote       bool
	skipFirstText int
	imgSeq        int
	anchors       map[string]int
	headingIDs    parser.IDs
	coverTitle    string
	checkedFirst  bool
	outlineLevels []int
}

func (w *pdfWriter) availWidth() float64      { return w.rightEdge - w.leftEdge }
func (w *pdfWriter) remainingHeight() float64 { return (pdfPageH - pdfMargin) - w.doc.GetY() }

func (w *pdfWriter) getAnchorLink(slug string) int {
	key := strings.ToLower(strings.TrimSpace(slug))
	if id, ok := w.anchors[key]; ok {
		return id
	}
	id := w.doc.AddLink()
	w.anchors[key] = id
	return id
}

func (w *pdfWriter) setBodyFont(style string) {
	w.doc.SetFont("NotoSans", style, pdfBodyFontPt)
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

func headingMetrics(level int) (fontSize, lineH, spaceBefore, spaceAfter float64, underline bool) {
	switch level {
	case 1:
		return 18, 8.5, 6, 3.5, true
	case 2:
		return 14, 7.0, 5, 3.0, true
	case 3:
		return 12, 6.2, 4, 2.2, false
	default:
		return 10.5, 5.5, 3, 1.8, false
	}
}

func (w *pdfWriter) renderHeading(n *ast.Heading) {
	text := cleanHeadingText(w.extractPlainText(n))
	if text == "" {
		return
	}

	// Consume the first H1 if it was already used as the cover page title.
	if !w.checkedFirst {
		w.checkedFirst = true
		if n.Level == 1 && strings.EqualFold(text, w.coverTitle) {
			return
		}
	}

	fontSize, lineH, spaceBefore, spaceAfter, underline := headingMetrics(n.Level)

	// Look ahead through any consecutive subheadings AND the first content block
	// (e.g. a tall image or table right under a heading) so a heading is never
	// left orphaned at the bottom of a page.
	neededH := spaceBefore + lineH + spaceAfter
	var firstContent ast.Node
	for sib := n.NextSibling(); sib != nil; sib = sib.NextSibling() {
		if nextH, ok := sib.(*ast.Heading); ok {
			_, nLineH, nBefore, nAfter, _ := headingMetrics(nextH.Level)
			neededH += nBefore + nLineH + nAfter
			continue
		}
		firstContent = sib
		break
	}
	neededH += w.minFollowHeight(firstContent)

	if w.doc.GetY() > pdfMargin+2 {
		if w.remainingHeight() < neededH {
			w.doc.AddPage()
		} else {
			w.doc.Ln(spaceBefore)
		}
	}

	w.doc.SetLeftMargin(w.leftEdge)
	w.doc.SetX(w.leftEdge)

	bookmarkY := w.doc.GetY()
	slug := string(w.headingIDs.Generate([]byte(text), ast.KindHeading))
	w.doc.SetLink(w.getAnchorLink(slug), bookmarkY, w.doc.PageNo())

	w.doc.SetFont("NotoSans", "B", fontSize)
	w.doc.SetTextColor(31, 35, 40)

	safeText := sanitizePDFText(text)
	w.addBookmark(safeText, n.Level, bookmarkY)

	w.doc.MultiCell(w.availWidth(), lineH, safeText, "", "L", false)

	if underline {
		y := w.doc.GetY() + 1.0
		w.doc.SetDrawColor(216, 222, 228)
		w.doc.SetLineWidth(0.3)
		w.doc.Line(w.leftEdge, y, w.rightEdge, y)
		w.doc.SetY(y + 0.5)
	}
	w.doc.Ln(spaceAfter)
}

// addBookmark registers a PDF outline entry normalized so bookmark depth always
// starts at 0 and never skips intermediate levels (required by PDF/fpdf).
func (w *pdfWriter) addBookmark(title string, headingLevel int, y float64) {
	for len(w.outlineLevels) > 0 && w.outlineLevels[len(w.outlineLevels)-1] >= headingLevel {
		w.outlineLevels = w.outlineLevels[:len(w.outlineLevels)-1]
	}
	depth := len(w.outlineLevels)
	w.outlineLevels = append(w.outlineLevels, headingLevel)
	w.doc.Bookmark(title, depth, y)
}

func (w *pdfWriter) minFollowHeight(node ast.Node) float64 {
	if node == nil {
		return 18.0
	}
	switch n := node.(type) {
	case *ast.HTMLBlock:
		if len(extractImgSrcs(w.extractLines(n))) > 0 {
			return pdfMaxImgH + 6.0
		}
	case *ast.Paragraph:
		if len(w.collectStandaloneImages(n)) > 0 {
			return pdfMaxImgH + 6.0
		}
	case *ast.FencedCodeBlock:
		if strings.EqualFold(strings.TrimSpace(string(n.Language(w.src))), "mermaid") {
			return pdfMaxImgH + 6.0
		}
		return 24.0
	case *extast.Table:
		return 28.0
	}
	return 18.0
}

func (w *pdfWriter) renderParagraph(node ast.Node, addSpacing bool) {
	if imgs := w.collectStandaloneImages(node); len(imgs) > 0 {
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
			if w.skipFirstText > 0 {
				if w.skipFirstText >= len(seg) {
					w.skipFirstText -= len(seg)
					seg = ""
				} else {
					seg = seg[w.skipFirstText:]
					w.skipFirstText = 0
				}
			}
			w.writeStyledText(seg, st)
			if seg != "" || w.doc.GetX() > w.leftEdge+0.1 {
				if n.HardLineBreak() {
					w.doc.Ln(pdfBodyLineH)
					w.doc.SetX(w.leftEdge)
				} else if n.SoftLineBreak() {
					if w.skipFirstText > 0 {
						w.skipFirstText--
					} else {
						w.writeStyledText(" ", st)
					}
				}
			} else if n.SoftLineBreak() && w.skipFirstText > 0 {
				w.skipFirstText--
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
			w.doc.SetFont("NotoMono", "", 9.2)
			w.doc.SetTextColor(31, 35, 40)
			w.doc.Write(pdfBodyLineH, sanitizePDFText(w.extractPlainText(n)))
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
			for _, src := range extractImgSrcs(w.extractRawHTML(n)) {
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
	w.doc.SetFont("NotoSans", st.fpdfStyle(), pdfBodyFontPt)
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

		if w.remainingHeight() < pdfBodyLineH+2 {
			w.doc.AddPage()
		}

		marker := "•"
		if list.IsOrdered() {
			marker = fmt.Sprintf("%d.", itemNum)
			itemNum++
		}

		y := w.doc.GetY()
		w.setBodyFont("")
		w.doc.SetXY(bulletX, y)
		w.doc.CellFormat(indent-1.5, pdfBodyLineH, marker, "", 0, "L", false, 0, "")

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

func (w *pdfWriter) detectAlert(bq *ast.Blockquote) (alertSpec, int, bool) {
	firstPara, ok := bq.FirstChild().(*ast.Paragraph)
	if !ok {
		return alertSpec{}, 0, false
	}
	return parseAlertPrefix(w.extractPlainText(firstPara))
}

func (w *pdfWriter) drawAlertHeader(alert alertSpec, startY float64) {
	titleX := w.leftEdge
	if w.svg != nil {
		if iconPNG, _, _, err := w.svg.renderPNG(alert.iconSVG(), ""); err == nil {
			const iconSize = 3.8
			opts := fpdf.ImageOptions{ImageType: "PNG", ReadDpi: false}
			iconName := "alert_icon_" + alert.Key
			w.doc.RegisterImageOptionsReader(iconName, opts, bytes.NewReader(iconPNG))
			w.doc.ImageOptions(iconName, w.leftEdge, startY+0.7, iconSize, iconSize, false, opts, 0, "")
			titleX = w.leftEdge + iconSize + 1.6
		}
	}
	w.doc.SetXY(titleX, startY)
	w.doc.SetFont("NotoSans", "B", pdfBodyFontPt)
	w.doc.SetTextColor(alert.R, alert.G, alert.B)
	w.doc.CellFormat(w.rightEdge-titleX, pdfBodyLineH, alert.Label, "", 1, "L", false, 0, "")
	w.doc.Ln(1.0)
}

func (w *pdfWriter) renderBlockquote(bq *ast.Blockquote) {
	prevLeft, prevQuote := w.leftEdge, w.inQuote
	alert, stripN, isAlert := w.detectAlert(bq)

	barX := prevLeft + 1.5
	w.leftEdge = prevLeft + 6.0
	w.doc.SetLeftMargin(w.leftEdge)

	if isAlert {
		if w.remainingHeight() < 20 {
			w.doc.AddPage()
		}
		w.inQuote = false
		w.skipFirstText = stripN
	} else {
		w.inQuote = true
	}

	startPage, startY := w.doc.PageNo(), w.doc.GetY()
	if isAlert {
		w.drawAlertHeader(alert, startY)
	}

	w.renderChildren(bq)
	w.skipFirstText = 0
	endPage, endY := w.doc.PageNo(), w.doc.GetY()

	if startPage == endPage && endY > startY {
		if isAlert {
			w.doc.SetDrawColor(alert.R, alert.G, alert.B)
			w.doc.SetLineWidth(1.1)
		} else {
			w.doc.SetDrawColor(208, 215, 222)
			w.doc.SetLineWidth(0.9)
		}
		w.doc.Line(barX, startY, barX, endY-1.5)
	}

	w.leftEdge, w.inQuote = prevLeft, prevQuote
	w.doc.SetLeftMargin(prevLeft)
	w.doc.Ln(1.5)
}

func (w *pdfWriter) renderFencedCodeBlock(n *ast.FencedCodeBlock) {
	lang := strings.ToLower(strings.TrimSpace(string(n.Language(w.src))))
	code := strings.TrimRight(w.extractLines(n), "\n")
	if lang == "mermaid" {
		w.renderMermaidDiagram(code)
		return
	}
	w.drawCodeBox(code)
}

func (w *pdfWriter) renderCodeBlock(n *ast.CodeBlock) {
	w.drawCodeBox(strings.TrimRight(w.extractLines(n), "\n"))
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
	w.doc.SetFont("NotoMono", "", codePt)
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

	x, y := w.leftEdge, w.doc.GetY()
	w.doc.SetTextColor(31, 35, 40)

	if boxH <= w.remainingHeight() {
		w.doc.SetFillColor(246, 248, 250)
		w.doc.SetDrawColor(216, 222, 228)
		w.doc.SetLineWidth(0.25)
		w.doc.RoundedRect(x, y, w.availWidth(), boxH, 1.5, "1234", "FD")
		w.doc.SetXY(x+pad, y+pad)
		for _, ln := range wrapped {
			w.doc.SetX(x + pad)
			w.doc.CellFormat(innerW, codeLine, ln, "", 1, "L", false, 0, "")
		}
		w.doc.SetY(y + boxH + 3.0)
		return
	}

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
	for _, src := range extractImgSrcs(w.extractLines(n)) {
		w.renderImage(src)
	}
}

type pdfTableRow struct {
	isHeader bool
	cells    []string
}

func (w *pdfWriter) computeTableColWidths(rows []pdfTableRow, numCols int, cellPadX, tablePt float64) []float64 {
	avail := w.availWidth()
	maxMinCap := avail * 0.35
	minW := make([]float64, numCols)
	prefW := make([]float64, numCols)

	w.doc.SetFont("NotoSans", "B", tablePt)
	for _, r := range rows {
		for i, c := range r.cells {
			clean := sanitizePDFText(c)
			if full := w.doc.GetStringWidth(clean) + 2*cellPadX + 2; full > prefW[i] {
				prefW[i] = full
			}
			for _, word := range strings.Fields(clean) {
				ww := w.doc.GetStringWidth(word) + 2*cellPadX + 2
				if ww > maxMinCap {
					ww = maxMinCap
				}
				if ww > minW[i] {
					minW[i] = ww
				}
			}
		}
	}

	sumMin, sumPref := 0.0, 0.0
	for i := 0; i < numCols; i++ {
		if minW[i] < 14 {
			minW[i] = 14
		}
		if prefW[i] < minW[i] {
			prefW[i] = minW[i]
		}
		if prefW[i] > avail {
			prefW[i] = avail
		}
		sumMin += minW[i]
		sumPref += prefW[i]
	}

	colW := make([]float64, numCols)
	switch {
	case sumMin >= avail:
		for i := 0; i < numCols; i++ {
			colW[i] = (minW[i] / sumMin) * avail
		}
	case sumPref <= avail:
		extra := avail - sumPref
		for i := 0; i < numCols; i++ {
			colW[i] = prefW[i] + extra*(prefW[i]/sumPref)
		}
	default:
		extra := avail - sumMin
		sumWant := sumPref - sumMin
		for i := 0; i < numCols; i++ {
			colW[i] = minW[i] + extra*((prefW[i]-minW[i])/sumWant)
		}
	}
	return colW
}

func (w *pdfWriter) renderTable(tbl *extast.Table) {
	var rows []pdfTableRow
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
		rows = append(rows, pdfTableRow{isHeader: isHeader, cells: cells})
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

	colW := w.computeTableColWidths(rows, numCols, cellPadX, tablePt)

	for idx, r := range rows {
		style := ""
		if r.isHeader {
			style = "B"
		}
		w.doc.SetFont("NotoSans", style, tablePt)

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
			wrappedCells[i] = wrapUTF8(w.doc, txt, inner)
			if len(wrappedCells[i]) > maxLines {
				maxLines = len(wrappedCells[i])
			}
		}

		rowH := float64(maxLines)*tableLine + 2*cellPadY
		if w.remainingHeight() < rowH {
			w.doc.AddPage()
		}

		y, x := w.doc.GetY(), w.leftEdge
		w.doc.SetDrawColor(208, 215, 222)
		w.doc.SetLineWidth(0.25)
		w.doc.SetTextColor(31, 35, 40)

		for i := 0; i < numCols; i++ {
			if r.isHeader || idx%2 == 1 {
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

	var imgType string
	var imgW, imgH int

	switch strings.ToLower(filepath.Ext(fullPath)) {
	case ".svg":
		pngData, pw, ph, err := w.svg.renderPNG(data, filepath.Dir(fullPath))
		if err != nil {
			return
		}
		data, imgType, imgW, imgH = pngData, "PNG", pw, ph
	case ".png", ".jpg", ".jpeg", ".gif":
		cfg, format, err := image.DecodeConfig(bytes.NewReader(data))
		if err != nil || cfg.Width <= 0 || cfg.Height <= 0 {
			return
		}
		imgType = strings.ToUpper(format)
		if imgType == "JPEG" {
			imgType = "JPG"
		}
		imgW, imgH = cfg.Width, cfg.Height
	default:
		return
	}

	maxW := pdfMaxImgW
	if maxW > w.availWidth() {
		maxW = w.availWidth()
	}
	w.placeImage(data, imgType, imgW, imgH, maxW, pdfMaxImgH)
}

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
	pngData, imgW, imgH, err := w.svg.renderPNG([]byte(svg), "")
	if err != nil || imgW <= 0 || imgH <= 0 {
		w.drawCodeBox(src)
		return
	}
	w.placeImage(pngData, "PNG", imgW, imgH, w.availWidth(), pdfPageH-2*pdfMargin-8.0)
}

func (w *pdfWriter) placeImage(data []byte, imgType string, imgW, imgH int, maxW, maxH float64) {
	aspect := float64(imgH) / float64(imgW)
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
	imgName := fmt.Sprintf("img_%d", w.imgSeq)
	opts := fpdf.ImageOptions{ImageType: imgType, ReadDpi: false}
	w.doc.RegisterImageOptionsReader(imgName, opts, bytes.NewReader(data))

	x := w.leftEdge + (w.availWidth()-drawW)/2.0
	y := w.doc.GetY() + 1.5
	w.doc.ImageOptions(imgName, x, y, drawW, drawH, false, opts, 0, "")
	w.doc.SetY(y + drawH + 3.5)
}

// Helpers

var reImgSrc = regexp.MustCompile(`(?i)<img\b[^>]*\bsrc\s*=\s*(?:"([^"]*)"|'([^']*)')`)

func extractImgSrcs(rawHTML string) []string {
	var srcs []string
	for _, m := range reImgSrc.FindAllStringSubmatch(rawHTML, -1) {
		if m[1] != "" {
			srcs = append(srcs, m[1])
		} else if m[2] != "" {
			srcs = append(srcs, m[2])
		}
	}
	return srcs
}

func (w *pdfWriter) extractLines(n ast.Node) string {
	var buf bytes.Buffer
	lines := n.Lines()
	for i := 0; i < lines.Len(); i++ {
		seg := lines.At(i)
		buf.Write(seg.Value(w.src))
	}
	return buf.String()
}

func (w *pdfWriter) extractRawHTML(n *ast.RawHTML) string {
	var buf bytes.Buffer
	for i := 0; i < n.Segments.Len(); i++ {
		seg := n.Segments.At(i)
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

func sanitizePDFText(s string) string {
	if s == "" {
		return ""
	}
	var b strings.Builder
	b.Grow(len(s))
	for len(s) > 0 {
		r, size := utf8.DecodeRuneInString(s)
		s = s[size:]
		if (r == utf8.RuneError && size == 1) || r == '\uFE0F' || r == '\u200D' {
			continue
		}
		if r > 0xFFFF {
			switch r {
			case '✅':
				b.WriteString("[OK]")
			case '❌':
				b.WriteString("[X]")
			case '⚠':
				b.WriteString("[!]")
			}
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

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
		if cur.Len() > 0 {
			flush()
		}
		if doc.GetStringWidth(word) <= maxW {
			cur.WriteString(word)
			continue
		}
		for _, r := range word {
			if cur.Len() > 0 && doc.GetStringWidth(cur.String()+string(r)) > maxW {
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
