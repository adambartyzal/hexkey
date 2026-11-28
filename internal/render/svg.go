package render

import (
	"bytes"
	"context"
	"crypto/sha256"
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
	"regexp"
	"strconv"
	"strings"
	"sync"

	resvg "github.com/kanrichan/resvg-go"
	xdraw "golang.org/x/image/draw"
)

type cachedPNG struct {
	data []byte
	w, h int
}

// svgRasterizer converts SVG documents (Mermaid diagrams and Inkscape SVGs with
// embedded raster layers) to PNGs via an embedded pure-Go WASM resvg runtime.
type svgRasterizer struct {
	mu    sync.Mutex
	ctx   *resvg.Context
	ren   *resvg.Renderer
	cache map[string]cachedPNG
}

func newSVGRasterizer() (*svgRasterizer, error) {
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

	return &svgRasterizer{
		ctx:   rctx,
		ren:   ren,
		cache: make(map[string]cachedPNG),
	}, nil
}

func (s *svgRasterizer) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ren != nil {
		_ = s.ren.Close()
		s.ren = nil
	}
	if s.ctx != nil {
		err := s.ctx.Close()
		s.ctx = nil
		return err
	}
	return nil
}

var (
	reBase64DataURI = regexp.MustCompile(`(data:image/[a-zA-Z0-9.+-]+;base64,)([^"']+)`)
	reSVGFontFamily = regexp.MustCompile(`font-family="[^"]*"`)
)

func (s *svgRasterizer) renderPNG(svgBytes []byte, resourcesDir string) ([]byte, int, int, error) {
	cleaned := cleanSVGForResvg(svgBytes)
	sum := sha256.Sum256(cleaned)
	key := hex.EncodeToString(sum[:])

	s.mu.Lock()
	defer s.mu.Unlock()

	if c, ok := s.cache[key]; ok {
		return c.data, c.w, c.h, nil
	}
	if s.ren == nil {
		return nil, 0, 0, fmt.Errorf("resvg renderer closed")
	}
	if resourcesDir != "" {
		_ = s.ren.SetResourcesDir(resourcesDir)
	}

	pngData, err := s.ren.Render(cleaned)
	if err != nil {
		return nil, 0, 0, err
	}

	// Composite visible embedded <image data:...> rasters underneath resvg's vector layer,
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
	s.cache[key] = cachedPNG{data: pngData, w: cfg.Width, h: cfg.Height}
	return pngData, cfg.Width, cfg.Height, nil
}

func cleanSVGForResvg(svgBytes []byte) []byte {
	out := reBase64DataURI.ReplaceAllFunc(svgBytes, func(match []byte) []byte {
		sub := reBase64DataURI.FindSubmatch(match)
		if len(sub) < 3 {
			return match
		}
		payload := string(sub[2])
		for _, bad := range []string{"&#10;", "&#13;", "\n", "\r", " ", "\t"} {
			payload = strings.ReplaceAll(payload, bad, "")
		}
		res := make([]byte, 0, len(sub[1])+len(payload))
		res = append(res, sub[1]...)
		res = append(res, payload...)
		return res
	})
	return reSVGFontFamily.ReplaceAll(out, []byte(`font-family="Noto Sans"`))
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
				if strings.Contains(strings.ReplaceAll(strings.ToLower(a.Value), " ", ""), "display:none") {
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
		if err == io.EOF || err != nil {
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
					if decoded, err := base64.StdEncoding.DecodeString(href[idx+len(";base64,"):]); err == nil {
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
	v, _ := strconv.ParseFloat(strings.TrimSuffix(strings.TrimSpace(s), "px"), 64)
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
		w, h := int(r.w), int(r.h)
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
