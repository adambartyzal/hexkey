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
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"

	"hexkey/internal/auth"
	"hexkey/internal/gitsync"
	"hexkey/internal/render"
	"hexkey/internal/store"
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

// Config configures the Hexkey HTTP server. Store, Auth, and Syncer are optional;
// when Store is nil, Hexkey runs in open (no-login) mode.
type Config struct {
	ContentDir string
	SiteName   string
	Renderer   *render.MarkdownRenderer
	PDF        *render.PDFRenderer
	Store      *store.Store
	Auth       *auth.Manager
	Syncer     *gitsync.Syncer
}

// Server serves rendered Markdown pages, PDF exports, static assets, and optional auth/admin UI.
type Server struct {
	contentDir string
	siteName   string
	rootMu     sync.RWMutex
	root       *os.Root
	renderer   *render.MarkdownRenderer
	pdf        *render.PDFRenderer
	store      *store.Store
	auth       *auth.Manager
	syncer     *gitsync.Syncer
	pageTmpl   *template.Template
	errorTmpl  *template.Template
	loginTmpl  *template.Template
	setupTmpl  *template.Template
	adminTmpl  *template.Template
	styleCSS   []byte
	faviconSVG []byte
	styleHash  string
	mux        *http.ServeMux
}

// NewServer creates a new HTTP Server from Config.
func NewServer(cfg Config) (*Server, error) {
	siteName := strings.TrimSpace(cfg.SiteName)
	if siteName == "" {
		siteName = "Hexkey"
	}
	absDir, err := filepath.Abs(cfg.ContentDir)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(absDir, 0o755); err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(absDir)
	if err != nil {
		return nil, err
	}

	parseTmpl := func(name string) (*template.Template, error) {
		return template.ParseFS(assetsFS, "templates/"+name, "templates/partials.html")
	}
	pageTmpl, err := parseTmpl("page.html")
	if err != nil {
		root.Close()
		return nil, err
	}
	errorTmpl, err := parseTmpl("error.html")
	if err != nil {
		root.Close()
		return nil, err
	}
	loginTmpl, err := parseTmpl("login.html")
	if err != nil {
		root.Close()
		return nil, err
	}
	setupTmpl, err := parseTmpl("setup.html")
	if err != nil {
		root.Close()
		return nil, err
	}
	adminTmpl, err := parseTmpl("admin.html")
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
		renderer:   cfg.Renderer,
		pdf:        cfg.PDF,
		store:      cfg.Store,
		auth:       cfg.Auth,
		syncer:     cfg.Syncer,
		pageTmpl:   pageTmpl,
		errorTmpl:  errorTmpl,
		loginTmpl:  loginTmpl,
		setupTmpl:  setupTmpl,
		adminTmpl:  adminTmpl,
		styleCSS:   styleCSS,
		faviconSVG: faviconSVG,
		styleHash:  hex.EncodeToString(sum[:4]),
		mux:        http.NewServeMux(),
	}

	// Public assets & theme toggle
	s.mux.HandleFunc("GET /static/style.css", s.handleStyleCSS)
	s.mux.HandleFunc("GET /favicon.svg", s.handleFavicon)
	s.mux.HandleFunc("GET /favicon.ico", s.handleFavicon)
	s.mux.HandleFunc("POST /theme", s.handleTheme)

	// Auth & Admin routes
	s.mux.HandleFunc("GET /login", s.handleLoginGet)
	s.mux.HandleFunc("POST /login", s.handleLoginPost)
	s.mux.HandleFunc("GET /setup", s.handleSetupGet)
	s.mux.HandleFunc("POST /setup", s.handleSetupPost)
	s.mux.HandleFunc("POST /logout", s.handleLogout)
	s.mux.HandleFunc("GET /admin", s.handleAdminGet)
	s.mux.HandleFunc("POST /admin/users/create", s.handleAdminUserCreate)
	s.mux.HandleFunc("POST /admin/users/role", s.handleAdminUserRole)
	s.mux.HandleFunc("POST /admin/users/reset-password", s.handleAdminUserResetPassword)
	s.mux.HandleFunc("POST /admin/users/delete", s.handleAdminUserDelete)
	s.mux.HandleFunc("POST /admin/users/docs", s.handleAdminUserDocs)
	s.mux.HandleFunc("POST /admin/git/sync", s.handleAdminGitSync)
	s.mux.HandleFunc("POST /admin/settings", s.handleAdminSettings)
	s.mux.HandleFunc("GET /admin/logo", s.handleAdminLogo)

	// Content & PDF routes
	s.mux.HandleFunc("GET /pdf/{path...}", s.handlePDF)
	s.mux.HandleFunc("GET /", s.handleContent)

	return s, nil
}

// Close releases the underlying content directory handle.
func (s *Server) Close() error {
	s.rootMu.Lock()
	defer s.rootMu.Unlock()
	if s.root != nil {
		err := s.root.Close()
		s.root = nil
		return err
	}
	return nil
}

func (s *Server) reopenRoot() error {
	newRoot, err := os.OpenRoot(s.contentDir)
	if err != nil {
		return err
	}
	s.rootMu.Lock()
	old := s.root
	s.root = newRoot
	s.rootMu.Unlock()
	if old != nil {
		_ = old.Close()
	}
	return nil
}

// ServeHTTP implements http.Handler.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mux.ServeHTTP(w, r)
}

func (s *Server) currentSiteName() string {
	if s.store != nil {
		if v, err := s.store.GetSetting("site_name"); err == nil && strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return s.siteName
}

func (s *Server) currentUser(r *http.Request) *store.User {
	if s.store == nil || s.auth == nil {
		return nil
	}
	uid, ok := s.auth.VerifySession(r)
	if !ok {
		return nil
	}
	u, err := s.store.GetUserByID(uid)
	if err != nil || !u.HasPassword {
		return nil
	}
	return u
}

func (s *Server) requireAuth(w http.ResponseWriter, r *http.Request) (*store.User, bool) {
	if s.store == nil {
		return nil, true
	}
	u := s.currentUser(r)
	if u == nil {
		http.Redirect(w, r, "/login?next="+url.QueryEscape(r.URL.RequestURI()), http.StatusSeeOther)
		return nil, false
	}
	return u, true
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
	u, ok := s.requireAuth(w, r)
	if !ok {
		return
	}

	theme := currentTheme(r)
	rel := cleanRelPath(r.URL.Path)

	if rel == "" {
		s.serveIndex(w, r, theme, u)
		return
	}
	if !isAllowedPath(rel) {
		s.renderError(w, http.StatusNotFound, "Not Found", "The requested document could not be found.", theme, r.URL.RequestURI(), u)
		return
	}

	if mdRel, isIndex, ok := s.resolveMarkdown(rel); ok {
		if isIndex && mdRel == "index.md" {
			s.serveIndex(w, r, theme, u)
			return
		}
		if !s.canAccessMarkdown(u, mdRel) {
			s.renderError(w, http.StatusNotFound, "Not Found", "The requested document could not be found.", theme, r.URL.RequestURI(), u)
			return
		}
		s.serveMarkdown(w, r, mdRel, isIndex, theme, u)
		return
	}

	if info, err := s.statFile(rel); err == nil && !info.IsDir() {
		if !s.canAccessAsset(u, rel) {
			s.renderError(w, http.StatusNotFound, "Not Found", "The requested document could not be found.", theme, r.URL.RequestURI(), u)
			return
		}
		s.serveStaticFile(w, r, rel, info)
		return
	}

	s.renderError(w, http.StatusNotFound, "Not Found", "The requested document could not be found.", theme, r.URL.RequestURI(), u)
}

func (s *Server) handlePDF(w http.ResponseWriter, r *http.Request) {
	u, ok := s.requireAuth(w, r)
	if !ok {
		return
	}

	theme := currentTheme(r)
	if s.pdf == nil {
		s.renderError(w, http.StatusServiceUnavailable, "PDF Unavailable", "PDF generator is not initialized.", theme, r.URL.RequestURI(), u)
		return
	}

	rel := cleanRelPath(r.PathValue("path"))
	if rel != "" && !isAllowedPath(rel) {
		s.renderError(w, http.StatusNotFound, "Not Found", "The requested document could not be found.", theme, r.URL.RequestURI(), u)
		return
	}

	mdRel, isIndex, ok := s.resolveMarkdown(rel)
	if !ok || (!isIndex && !s.canAccessMarkdown(u, mdRel)) {
		s.renderError(w, http.StatusNotFound, "Not Found", "The requested document could not be found.", theme, r.URL.RequestURI(), u)
		return
	}

	src, err := s.readFile(mdRel)
	if err != nil {
		s.renderError(w, http.StatusNotFound, "Not Found", "The requested document could not be found.", theme, r.URL.RequestURI(), u)
		return
	}

	title := s.documentTitle(mdRel, src, isIndex)
	baseDir := filepath.Dir(filepath.Join(s.contentDir, filepath.FromSlash(mdRel)))

	pdfBytes, err := s.pdf.RenderPDF(title, src, baseDir)
	if err != nil {
		s.renderError(w, http.StatusInternalServerError, "PDF Error", "Failed to generate PDF document.", theme, r.URL.RequestURI(), u)
		return
	}

	downloadName := strings.TrimSuffix(path.Base(mdRel), path.Ext(mdRel)) + ".pdf"
	w.Header().Set("Content-Type", "application/pdf")
	w.Header().Set("Content-Disposition", `inline; filename="`+downloadName+`"`)
	_, _ = w.Write(pdfBytes)
}

func (s *Server) statFile(rel string) (fs.FileInfo, error) {
	s.rootMu.RLock()
	defer s.rootMu.RUnlock()
	return s.root.Stat(rel)
}

func (s *Server) readFile(relPath string) ([]byte, error) {
	s.rootMu.RLock()
	defer s.rootMu.RUnlock()
	f, err := s.root.Open(relPath)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return io.ReadAll(f)
}

func (s *Server) resolveMarkdown(rel string) (mdRel string, isIndex bool, ok bool) {
	if rel == "" {
		return "index.md", true, true
	}
	if info, err := s.statFile(rel); err == nil {
		if info.IsDir() {
			idx := path.Join(rel, "index.md")
			if idxInfo, idxErr := s.statFile(idx); idxErr == nil && !idxInfo.IsDir() {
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
		if info, err := s.statFile(candidate); err == nil && !info.IsDir() {
			return candidate, false, true
		}
	}
	return "", false, false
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
	LoggedIn   bool
	IsAdmin    bool
	Content    template.HTML
}

func (s *Server) serveIndex(w http.ResponseWriter, r *http.Request, theme string, u *store.User) {
	src := s.buildFilteredIndex(u)
	rendered, err := s.renderer.Render(src, theme)
	if err != nil {
		s.renderError(w, http.StatusInternalServerError, "Render Error", "Failed to render Markdown.", theme, r.URL.RequestURI(), u)
		return
	}

	data := pageData{
		SiteName:   s.currentSiteName(),
		Title:      s.documentTitle("index.md", src, true),
		Theme:      theme,
		NextTheme:  otherTheme(theme),
		CurrentURL: r.URL.RequestURI(),
		StyleHash:  s.styleHash,
		IsIndex:    true,
		LoggedIn:   u != nil,
		IsAdmin:    u != nil && u.IsAdmin(),
		Content:    template.HTML(rendered),
	}
	execHTML(w, func(buf *bytes.Buffer) error { return s.pageTmpl.Execute(buf, data) }, http.StatusOK)
}

func (s *Server) serveMarkdown(w http.ResponseWriter, r *http.Request, relPath string, isIndex bool, theme string, u *store.User) {
	src, err := s.readFile(relPath)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			s.renderError(w, http.StatusNotFound, "Not Found", "The requested document could not be found.", theme, r.URL.RequestURI(), u)
			return
		}
		s.renderError(w, http.StatusInternalServerError, "Server Error", "Failed to load document.", theme, r.URL.RequestURI(), u)
		return
	}

	rendered, err := s.renderer.Render(src, theme)
	if err != nil {
		s.renderError(w, http.StatusInternalServerError, "Render Error", "Failed to render Markdown.", theme, r.URL.RequestURI(), u)
		return
	}

	pdfURL := ""
	if s.pdf != nil && !isIndex {
		pdfURL = "/pdf/" + strings.TrimSuffix(relPath, ".md")
	}

	data := pageData{
		SiteName:   s.currentSiteName(),
		Title:      s.documentTitle(relPath, src, isIndex),
		Theme:      theme,
		NextTheme:  otherTheme(theme),
		CurrentURL: r.URL.RequestURI(),
		PDFURL:     pdfURL,
		StyleHash:  s.styleHash,
		IsIndex:    isIndex,
		LoggedIn:   u != nil,
		IsAdmin:    u != nil && u.IsAdmin(),
		Content:    template.HTML(rendered),
	}
	execHTML(w, func(buf *bytes.Buffer) error { return s.pageTmpl.Execute(buf, data) }, http.StatusOK)
}

func (s *Server) serveStaticFile(w http.ResponseWriter, r *http.Request, relPath string, info fs.FileInfo) {
	s.rootMu.RLock()
	f, err := s.root.Open(relPath)
	s.rootMu.RUnlock()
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
	LoggedIn   bool
	IsAdmin    bool
}

func (s *Server) renderError(w http.ResponseWriter, code int, title, message, theme, currentURL string, u *store.User) {
	data := errorData{
		SiteName:   s.currentSiteName(),
		Code:       code,
		Title:      title,
		Message:    message,
		Theme:      theme,
		NextTheme:  otherTheme(theme),
		CurrentURL: currentURL,
		StyleHash:  s.styleHash,
		LoggedIn:   u != nil,
		IsAdmin:    u != nil && u.IsAdmin(),
	}
	execHTML(w, func(buf *bytes.Buffer) error { return s.errorTmpl.Execute(buf, data) }, code)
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
		return s.currentSiteName()
	}
	base := path.Base(relPath)
	base = strings.TrimSuffix(base, path.Ext(base))
	base = strings.ReplaceAll(base, "-", " ")
	base = strings.ReplaceAll(base, "_", " ")
	base = strings.TrimSpace(base)
	if base == "" {
		return s.currentSiteName()
	}
	return base
}
