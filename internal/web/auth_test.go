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

	"hexkey/internal/auth"
	"hexkey/internal/gitsync"
	"hexkey/internal/render"
	"hexkey/internal/store"
)

func newAuthTestServer(t *testing.T) (*Server, *store.Store) {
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

	tmp := t.TempDir()
	dbPath := filepath.Join(tmp, "hexkey.db")
	st, err := store.Open(dbPath)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	if err := st.UpsertAdmin("admin", "adminpass"); err != nil {
		t.Fatalf("UpsertAdmin: %v", err)
	}
	secret, err := st.GetOrCreateSecret()
	if err != nil {
		t.Fatalf("GetOrCreateSecret: %v", err)
	}

	contentDir := filepath.Join(tmp, "content")
	imgDir := filepath.Join(contentDir, "images")
	if err := os.MkdirAll(imgDir, 0o755); err != nil {
		t.Fatalf("mkdir images: %v", err)
	}

	writeFile := func(rel, body string) {
		if err := os.WriteFile(filepath.Join(contentDir, rel), []byte(body), 0o644); err != nil {
			t.Fatalf("write %s: %v", rel, err)
		}
	}
	writeFile("index.md", "# Docs\n\n- [Public Guide](Public)\n- [Secret Guide](Secret)\n")
	writeFile("Public.md", "# Public Guide\n\n<img src=\"./images/public.jpg\">\n")
	writeFile("Secret.md", "# Secret Guide\n\n<img src=\"./images/secret.jpg\">\n")

	rgba := image.NewRGBA(image.Rect(0, 0, 8, 8))
	rgba.Set(0, 0, color.RGBA{10, 20, 30, 255})
	var jpgBuf bytes.Buffer
	_ = jpeg.Encode(&jpgBuf, rgba, nil)
	_ = os.WriteFile(filepath.Join(imgDir, "public.jpg"), jpgBuf.Bytes(), 0o644)
	_ = os.WriteFile(filepath.Join(imgDir, "secret.jpg"), jpgBuf.Bytes(), 0o644)

	srv, err := NewServer(Config{
		ContentDir: contentDir,
		SiteName:   "Hexkey",
		Renderer:   mdRenderer,
		PDF:        pdfRenderer,
		Store:      st,
		Auth:       auth.NewManager(secret),
		Syncer:     gitsync.NewSyncer(),
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	t.Cleanup(func() { _ = srv.Close() })
	return srv, st
}

func loginCookie(t *testing.T, srv *Server, username, password string) *http.Cookie {
	t.Helper()
	form := url.Values{"username": {username}, "password": {password}}
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/login", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("login %s failed: status %d", username, rec.Code)
	}
	for _, c := range rec.Result().Cookies() {
		if c.Name == "hexkey_session" {
			return c
		}
	}
	t.Fatalf("missing session cookie for %s", username)
	return nil
}

func TestAuthAndPerUserAccessControl(t *testing.T) {
	srv, st := newAuthTestServer(t)

	// 1. Unauthenticated requests must redirect to /login
	for _, u := range []string{"/", "/Public", "/pdf/Public", "/images/public.jpg", "/admin"} {
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, u, nil))
		if rec.Code != http.StatusSeeOther || !strings.HasPrefix(rec.Header().Get("Location"), "/login") {
			t.Errorf("unauthenticated GET %s: got %d (%s), want redirect to /login", u, rec.Code, rec.Header().Get("Location"))
		}
	}

	// 2. Admin creates user "bob" and assigns only Public.md
	bob, err := st.CreateUser("bob", "bobpass", false)
	if err != nil {
		t.Fatalf("CreateUser bob: %v", err)
	}
	if err := st.SetAllowedDocs(bob.ID, []string{"Public.md"}); err != nil {
		t.Fatalf("SetAllowedDocs: %v", err)
	}

	adminCookie := loginCookie(t, srv, "admin", "adminpass")
	bobCookie := loginCookie(t, srv, "bob", "bobpass")

	// 3. Admin can see /admin, /Secret, /images/secret.jpg
	for _, u := range []string{"/admin", "/Secret", "/images/secret.jpg"} {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, u, nil)
		req.AddCookie(adminCookie)
		srv.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Errorf("admin GET %s: got %d, want 200", u, rec.Code)
		}
	}

	// 4. Bob's index shows Public Guide and hides Secret Guide
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.AddCookie(bobCookie)
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("bob GET /: status %d", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "Public Guide") {
		t.Errorf("bob index should contain Public Guide")
	}
	if strings.Contains(rec.Body.String(), "Secret Guide") {
		t.Errorf("bob index must NOT contain Secret Guide")
	}

	// 5. Bob can access Public.md, /pdf/Public, and /images/public.jpg
	for _, u := range []string{"/Public", "/pdf/Public", "/images/public.jpg"} {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, u, nil)
		req.AddCookie(bobCookie)
		srv.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Errorf("bob GET %s: got %d, want 200", u, rec.Code)
		}
	}

	// 6. Bob is denied Secret.md, /pdf/Secret, /images/secret.jpg, and /admin
	for _, tc := range []struct {
		url  string
		want int
	}{
		{"/Secret", http.StatusNotFound},
		{"/pdf/Secret", http.StatusNotFound},
		{"/images/secret.jpg", http.StatusNotFound},
		{"/admin", http.StatusForbidden},
	} {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, tc.url, nil)
		req.AddCookie(bobCookie)
		srv.ServeHTTP(rec, req)
		if rec.Code != tc.want {
			t.Errorf("bob GET %s: got %d, want %d", tc.url, rec.Code, tc.want)
		}
	}
}
