package web

import (
	"bytes"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"errors"
	"html/template"
	"io"
	"io/fs"
	"mime"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"

	"hexkey/internal/render"
)

//go:embed templates/*.html static/style.css static/favicon.svg
var assetsFS embed.FS

const themeCookieName = "hexkey_theme"

var blockedExtensions = map[string]bool{
	".sh": true, ".bash": true, ".zsh": true,
	".go": true, ".py": true,
	".db": true, ".sqlite": true, ".env": true,
	".exe": true, ".bat": true, ".ps1": true,
}

// Server serves rendered Markdown pages, PDF exports, and static assets from a content directory.
type Server struct {
	contentDir string
	siteName   string
	root       *os.Root
	renderer   *render.MarkdownRenderer
	pdf        *render.PDFRenderer
	pageTmpl   *template.Template
	errorTmpl  *template.Template
	styleCSS   []byte
	faviconSVG []byte
	styleHash  string
	mux        *http.ServeMux
}

// NewServer creates a new HTTP Server rooted at contentDir.
func NewServer(contentDir, siteName string, renderer *render.MarkdownRenderer, pdfRenderer *render.PDFRenderer) (*Server, error) {
	if strings.TrimSpace(siteName) == "" {
		siteName = "Hexkey"
	}
	absDir, err := filepath.Abs(contentDir)
	if err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(absDir)
	if err != nil {
		return nil, err
	}

	pageTmpl, err := template.ParseFS(assetsFS, "templates/page.html")
	if err != nil {
		root.Close()
		return nil, err
	}
	errorTmpl, err := template.ParseFS(assetsFS, "templates/error.html")
	if err != nil {
		root.Close()
		return nil, err
	}
	styleCSS, err := assetsFS.ReadFile("static/style.css")
	if err != nil {
		root.Close()
		return nil, err
	}
	faviconSVG, err := assetsFS.ReadFile("static/favicon.svg")
	if err != nil {
		root.Close()
		return nil, err
	}

	sum := sha256.Sum256(styleCSS)
	s := &Server{
		contentDir: absDir,
		siteName:   siteName,
		root:       root,
		renderer:   renderer,
		pdf:        pdfRenderer,
		pageTmpl:   pageTmpl,
		errorTmpl:  errorTmpl,
		styleCSS:   styleCSS,
		faviconSVG: faviconSVG,
		styleHash:  hex.EncodeToString(sum[:4]),
		mux:        http.NewServeMux(),
	}

	s.mux.HandleFunc("GET /static/style.css", s.handleStyleCSS)
	s.mux.HandleFunc("GET /favicon.svg", s.handleFavicon)
	s.mux.HandleFunc("GET /favicon.ico", s.handleFavicon)
	s.mux.HandleFunc("POST /theme", s.handleTheme)
	s.mux.HandleFunc("GET /pdf/{path...}", s.handlePDF)
	s.mux.HandleFunc("GET /", s.handleContent)

	return s, nil
}

// Close releases the underlying content directory handle.
func (s *Server) Close() error {
	if s.root != nil {
		return s.root.Close()
	}
	return nil
}

// ServeHTTP implements http.Handler.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mux.ServeHTTP(w, r)
}

func (s *Server) handleStyleCSS(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/css; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	_, _ = w.Write(s.styleCSS)
}

func (s *Server) handleFavicon(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "image/svg+xml")
	w.Header().Set("Cache-Control", "public, max-age=86400")
	_, _ = w.Write(s.faviconSVG)
}

func (s *Server) handleTheme(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, "Bad request", http.StatusBadRequest)
		return
	}

	theme := "light"
	if r.FormValue("theme") == "dark" {
		theme = "dark"
	}

	http.SetCookie(w, &http.Cookie{
		Name:     themeCookieName,
		Value:    theme,
		Path:     "/",
		MaxAge:   365 * 24 * 60 * 60,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
	})

	http.Redirect(w, r, sanitizeNextURL(r.FormValue("next")), http.StatusSeeOther)
}

func (s *Server) handleContent(w http.ResponseWriter, r *http.Request) {
	theme := currentTheme(r)
	rel := cleanRelPath(r.URL.Path)

	if rel == "" {
		s.serveMarkdown(w, r, "index.md", true, theme)
		return
	}
	if !isAllowedPath(rel) {
		s.renderError(w, http.StatusNotFound, "Not Found", "The requested document could not be found.", theme, r.URL.RequestURI())
		return
	}

	if mdRel, isIndex, ok := s.resolveMarkdown(rel); ok {
		s.serveMarkdown(w, r, mdRel, isIndex, theme)
		return
	}

	if info, err := s.root.Stat(rel); err == nil && !info.IsDir() {
		s.serveStaticFile(w, r, rel, info)
		return
	}

	s.renderError(w, http.StatusNotFound, "Not Found", "The requested document could not be found.", theme, r.URL.RequestURI())
}

func (s *Server) handlePDF(w http.ResponseWriter, r *http.Request) {
	theme := currentTheme(r)
	if s.pdf == nil {
		s.renderError(w, http.StatusServiceUnavailable, "PDF Unavailable", "PDF generator is not initialized.", theme, r.URL.RequestURI())
		return
	}

	rel := cleanRelPath(r.PathValue("path"))
	if rel != "" && !isAllowedPath(rel) {
		s.renderError(w, http.StatusNotFound, "Not Found", "The requested document could not be found.", theme, r.URL.RequestURI())
		return
	}

	mdRel, isIndex, ok := s.resolveMarkdown(rel)
	if !ok {
		s.renderError(w, http.StatusNotFound, "Not Found", "The requested document could not be found.", theme, r.URL.RequestURI())
		return
	}

	src, err := s.readFile(mdRel)
	if err != nil {
		s.renderError(w, http.StatusNotFound, "Not Found", "The requested document could not be found.", theme, r.URL.RequestURI())
		return
	}

	title := s.documentTitle(mdRel, src, isIndex)
	baseDir := filepath.Dir(filepath.Join(s.contentDir, filepath.FromSlash(mdRel)))

	pdfBytes, err := s.pdf.RenderPDF(title, src, baseDir)
	if err != nil {
		s.renderError(w, http.StatusInternalServerError, "PDF Error", "Failed to generate PDF document.", theme, r.URL.RequestURI())
		return
	}

	downloadName := strings.TrimSuffix(path.Base(mdRel), path.Ext(mdRel)) + ".pdf"
	w.Header().Set("Content-Type", "application/pdf")
	w.Header().Set("Content-Disposition", `inline; filename="`+downloadName+`"`)
	_, _ = w.Write(pdfBytes)
}

// resolveMarkdown resolves a clean relative path to a Markdown file (handling
// empty path -> index.md, directory -> dir/index.md, and wiki links without .md).
func (s *Server) resolveMarkdown(rel string) (mdRel string, isIndex bool, ok bool) {
	if rel == "" {
		return "index.md", true, true
	}
	if info, err := s.root.Stat(rel); err == nil {
		if info.IsDir() {
			idx := path.Join(rel, "index.md")
			if idxInfo, idxErr := s.root.Stat(idx); idxErr == nil && !idxInfo.IsDir() {
				return idx, true, true
			}
			return "", false, false
		}
		if strings.EqualFold(path.Ext(rel), ".md") {
			return rel, strings.EqualFold(path.Base(rel), "index.md"), true
		}
		return "", false, false
	}

	if !strings.EqualFold(path.Ext(rel), ".md") {
		candidate := rel + ".md"
		if info, err := s.root.Stat(candidate); err == nil && !info.IsDir() {
			return candidate, false, true
		}
	}
	return "", false, false
}

func (s *Server) readFile(relPath string) ([]byte, error) {
	f, err := s.root.Open(relPath)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return io.ReadAll(f)
}

type pageData struct {
	SiteName   string
	Title      string
	Theme      string
	NextTheme  string
	CurrentURL string
	PDFURL     string
	StyleHash  string
	IsIndex    bool
	Content    template.HTML
}

func (s *Server) serveMarkdown(w http.ResponseWriter, r *http.Request, relPath string, isIndex bool, theme string) {
	src, err := s.readFile(relPath)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			s.renderError(w, http.StatusNotFound, "Not Found", "The requested document could not be found.", theme, r.URL.RequestURI())
			return
		}
		s.renderError(w, http.StatusInternalServerError, "Server Error", "Failed to load document.", theme, r.URL.RequestURI())
		return
	}

	rendered, err := s.renderer.Render(src, theme)
	if err != nil {
		s.renderError(w, http.StatusInternalServerError, "Render Error", "Failed to render Markdown.", theme, r.URL.RequestURI())
		return
	}

	pdfURL := ""
	if s.pdf != nil && !isIndex {
		pdfURL = "/pdf/" + strings.TrimSuffix(relPath, ".md")
	}

	data := pageData{
		SiteName:   s.siteName,
		Title:      s.documentTitle(relPath, src, isIndex),
		Theme:      theme,
		NextTheme:  otherTheme(theme),
		CurrentURL: r.URL.RequestURI(),
		PDFURL:     pdfURL,
		StyleHash:  s.styleHash,
		IsIndex:    isIndex,
		Content:    template.HTML(rendered),
	}

	var buf bytes.Buffer
	if err := s.pageTmpl.Execute(&buf, data); err != nil {
		http.Error(w, "Template error", http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write(buf.Bytes())
}

func (s *Server) serveStaticFile(w http.ResponseWriter, r *http.Request, relPath string, info fs.FileInfo) {
	f, err := s.root.Open(relPath)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer f.Close()

	if ct := mime.TypeByExtension(filepath.Ext(relPath)); ct != "" {
		w.Header().Set("Content-Type", ct)
	}
	http.ServeContent(w, r, info.Name(), info.ModTime(), f)
}

type errorData struct {
	SiteName   string
	Code       int
	Title      string
	Message    string
	Theme      string
	NextTheme  string
	CurrentURL string
	StyleHash  string
}

func (s *Server) renderError(w http.ResponseWriter, code int, title, message, theme, currentURL string) {
	data := errorData{
		SiteName:   s.siteName,
		Code:       code,
		Title:      title,
		Message:    message,
		Theme:      theme,
		NextTheme:  otherTheme(theme),
		CurrentURL: currentURL,
		StyleHash:  s.styleHash,
	}

	var buf bytes.Buffer
	if err := s.errorTmpl.Execute(&buf, data); err != nil {
		http.Error(w, title, code)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(code)
	_, _ = w.Write(buf.Bytes())
}

func cleanRelPath(p string) string {
	return strings.TrimPrefix(path.Clean("/"+p), "/")
}

func currentTheme(r *http.Request) string {
	if c, err := r.Cookie(themeCookieName); err == nil && c.Value == "dark" {
		return "dark"
	}
	return "light"
}

func otherTheme(theme string) string {
	if theme == "dark" {
		return "light"
	}
	return "dark"
}

func sanitizeNextURL(raw string) string {
	if raw == "" || !strings.HasPrefix(raw, "/") || strings.HasPrefix(raw, "//") {
		return "/"
	}
	return raw
}

func isAllowedPath(rel string) bool {
	if rel == "" {
		return true
	}
	for _, seg := range strings.Split(rel, "/") {
		if seg == "" || seg == "." || seg == ".." || strings.HasPrefix(seg, ".") {
			return false
		}
	}
	return !blockedExtensions[strings.ToLower(path.Ext(rel))]
}

func (s *Server) documentTitle(relPath string, src []byte, isIndex bool) string {
	if h1 := render.ExtractFirstHeading(src); h1 != "" {
		lower := strings.ToLower(strings.TrimSpace(h1))
		if isIndex || (lower != "obsah" && lower != "table of contents" && lower != "toc") {
			return h1
		}
	}
	if isIndex {
		return s.siteName
	}
	base := path.Base(relPath)
	base = strings.TrimSuffix(base, path.Ext(base))
	base = strings.ReplaceAll(base, "-", " ")
	base = strings.ReplaceAll(base, "_", " ")
	base = strings.TrimSpace(base)
	if base == "" {
		return s.siteName
	}
	return base
}
