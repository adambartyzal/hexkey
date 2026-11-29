package web

import (
	"bytes"
	"image"
	"image/color"
	"image/jpeg"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"hexkey/internal/render"
)

func newTestServer(t *testing.T) *Server {
	t.Helper()
	mdRenderer, err := render.NewMarkdownRenderer()
	if err != nil {
		t.Fatalf("NewMarkdownRenderer: %v", err)
	}
	pdfRenderer, err := render.NewPDFRenderer(mdRenderer, "")
	if err != nil {
		t.Fatalf("NewPDFRenderer: %v", err)
	}
	t.Cleanup(func() { _ = pdfRenderer.Close() })

	contentDir := t.TempDir()
	imgDir := filepath.Join(contentDir, "images", "001_template")
	if err := os.MkdirAll(imgDir, 0o755); err != nil {
		t.Fatalf("mkdir images: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(contentDir, ".git"), 0o755); err != nil {
		t.Fatalf("mkdir .git: %v", err)
	}

	writeFile := func(rel, content string) {
		if err := os.WriteFile(filepath.Join(contentDir, rel), []byte(content), 0o644); err != nil {
			t.Fatalf("write %s: %v", rel, err)
		}
	}

	writeFile("index.md", "# Freebike manuals\n\n- [Šablona](Šablona)\n")
	writeFile("Šablona.md", "# Obsah <!-- omit in toc -->\n\n# 1. Předpříprava\n\n<img width=\"500\" src=\"./images/001_template/dough.jpg\">\n")
	writeFile("sync.sh", "#!/bin/sh\necho secret\n")
	writeFile(".git/config", "[core]\n")

	// Minimal valid JPEG fixture.
	rgba := image.NewRGBA(image.Rect(0, 0, 16, 16))
	rgba.Set(0, 0, color.RGBA{200, 100, 50, 255})
	var jpgBuf bytes.Buffer
	if err := jpeg.Encode(&jpgBuf, rgba, nil); err != nil {
		t.Fatalf("encode jpeg: %v", err)
	}
	if err := os.WriteFile(filepath.Join(imgDir, "dough.jpg"), jpgBuf.Bytes(), 0o644); err != nil {
		t.Fatalf("write jpeg: %v", err)
	}

	srv, err := NewServer(Config{
		ContentDir: contentDir,
		SiteName:   "Freebike Docs",
		Renderer:   mdRenderer,
		PDF:        pdfRenderer,
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	t.Cleanup(func() { _ = srv.Close() })
	return srv
}

func TestIndexAndWikiLinks(t *testing.T) {
	srv := newTestServer(t)

	// Index page
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	srv.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("GET /: status %d, want 200", rec.Code)
	}
	body := rec.Body.String()
	if !strings.Contains(body, "Freebike manuals") {
		t.Errorf("expected Freebike manuals in index body")
	}
	if strings.Contains(strings.ToLower(body), "<script") {
		t.Errorf("HTML must be strictly zero JS")
	}

	// Wiki link without .md and with Czech diacritics
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/"+url.PathEscape("Šablona"), nil)
	srv.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("GET /Šablona: status %d, want 200", rec.Code)
	}
	body = rec.Body.String()
	if !strings.Contains(body, `<span class="current-doc">Šablona</span>`) {
		t.Errorf("expected document title Šablona in header")
	}
	if !strings.Contains(body, `id="1-předpříprava"`) {
		t.Errorf("expected Czech heading anchor id")
	}
	if !strings.Contains(body, `src="./images/001_template/dough.jpg"`) {
		t.Errorf("expected inline img tag")
	}
}

func TestStaticAssetsAndBlockedFiles(t *testing.T) {
	srv := newTestServer(t)

	// Image asset
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/images/001_template/dough.jpg", nil)
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET image: status %d, want 200", rec.Code)
	}
	if !strings.HasPrefix(rec.Header().Get("Content-Type"), "image/jpeg") {
		t.Errorf("unexpected Content-Type: %s", rec.Header().Get("Content-Type"))
	}

	// Blocked script file and dotfiles
	for _, blocked := range []string{"/sync.sh", "/.git/config", "/%2e%2e/AGENTS.md"} {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, blocked, nil)
		srv.ServeHTTP(rec, req)
		if rec.Code != http.StatusNotFound {
			t.Errorf("GET %s: status %d, want 404", blocked, rec.Code)
		}
	}

	// ServeMux cleans /../AGENTS.md -> 307 redirect to /AGENTS.md -> 404
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/../AGENTS.md", nil)
	srv.ServeHTTP(rec, req)
	if rec.Code == http.StatusOK {
		t.Errorf("GET /../AGENTS.md must never return 200")
	}
}

func TestThemeToggle(t *testing.T) {
	srv := newTestServer(t)

	form := url.Values{}
	form.Set("theme", "dark")
	form.Set("next", "/Šablona")

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/theme", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	srv.ServeHTTP(rec, req)

	if rec.Code != http.StatusSeeOther {
		t.Fatalf("POST /theme: status %d, want 303", rec.Code)
	}
	cookies := rec.Result().Cookies()
	if len(cookies) == 0 || cookies[0].Name != themeCookieName || cookies[0].Value != "dark" {
		t.Fatalf("expected dark theme cookie, got %+v", cookies)
	}

	// Follow up with dark cookie
	rec2 := httptest.NewRecorder()
	req2 := httptest.NewRequest(http.MethodGet, "/", nil)
	req2.AddCookie(cookies[0])
	srv.ServeHTTP(rec2, req2)
	if !strings.Contains(rec2.Body.String(), `data-theme="dark"`) {
		t.Errorf("expected data-theme=\"dark\" when dark cookie is set")
	}
}

func TestPDFEndpoint(t *testing.T) {
	srv := newTestServer(t)

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/pdf/"+url.PathEscape("Šablona"), nil)
	srv.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("GET /pdf/Šablona: status %d, want 200", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); ct != "application/pdf" {
		t.Errorf("Content-Type = %q, want application/pdf", ct)
	}
	if !strings.HasPrefix(rec.Body.String(), "%PDF-") {
		t.Errorf("expected valid PDF bytes")
	}
}
