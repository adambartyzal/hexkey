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
	pdfRenderer, err := render.NewPDFRenderer(mdRenderer)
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
	if rec.Code != http.StatusSeeOther || strings.HasPrefix(rec.Header().Get("Location"), "/setup") {
		t.Fatalf("login %s failed: status %d loc=%s", username, rec.Code, rec.Header().Get("Location"))
	}
	for _, c := range rec.Result().Cookies() {
		if c.Name == "hexkey_session" {
			return c
		}
	}
	t.Fatalf("missing session cookie for %s", username)
	return nil
}

func setupPasswordCookie(t *testing.T, srv *Server, token, password string) *http.Cookie {
	t.Helper()
	form := url.Values{"token": {token}, "password": {password}, "confirm": {password}}
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/setup", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("setup with token failed: status %d body=%s", rec.Code, rec.Body.String())
	}
	for _, c := range rec.Result().Cookies() {
		if c.Name == "hexkey_session" {
			return c
		}
	}
	t.Fatalf("missing session cookie after setup")
	return nil
}

func TestAuthRolesAndInviteSetup(t *testing.T) {
	srv, st := newAuthTestServer(t)

	// 1. Unauthenticated requests must redirect to /login
	for _, u := range []string{"/", "/Public", "/pdf/Public", "/images/public.jpg", "/admin"} {
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, u, nil))
		if rec.Code != http.StatusSeeOther || !strings.HasPrefix(rec.Header().Get("Location"), "/login") {
			t.Errorf("unauthenticated GET %s: got %d (%s), want redirect to /login", u, rec.Code, rec.Header().Get("Location"))
		}
	}

	// 2. Admin creates restricted user "bob" and viewer "carol" — both get single-use invite tokens
	bob, err := st.CreateUser("bob", store.RoleUser)
	if err != nil {
		t.Fatalf("CreateUser bob: %v", err)
	}
	if !bob.HasValidInvite() {
		t.Fatalf("expected bob to have a valid invite token")
	}
	if err := st.SetAllowedDocs(bob.ID, []string{"Public.md"}); err != nil {
		t.Fatalf("SetAllowedDocs: %v", err)
	}
	carol, err := st.CreateUser("carol", store.RoleViewer)
	if err != nil {
		t.Fatalf("CreateUser carol: %v", err)
	}

	// 3. Pending user cannot log in or enumerate/hijack account via /login or /setup without token
	form := url.Values{"username": {"bob"}, "password": {""}}
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/login", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("pending user /login must return 401 (no setup redirect), got %d (%s)", rec.Code, rec.Header().Get("Location"))
	}

	for _, badURL := range []string{"/setup", "/setup?username=bob", "/setup?token=invalid-token"} {
		rec = httptest.NewRecorder()
		srv.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, badURL, nil))
		if rec.Code != http.StatusNotFound {
			t.Errorf("GET %s without valid invite token: got %d, want 404", badURL, rec.Code)
		}
	}

	// 4. Valid invite link renders setup form for bob, then sets password and signs in
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/setup?token="+bob.SetupToken, nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "bob") {
		t.Fatalf("GET /setup with valid token: got %d", rec.Code)
	}

	bobCookie := setupPasswordCookie(t, srv, bob.SetupToken, "bobsecret")
	carolCookie := setupPasswordCookie(t, srv, carol.SetupToken, "carolsecret")

	// Reusing bob's invite token must be rejected (404 Not Found)
	rec = httptest.NewRecorder()
	dupForm := url.Values{"token": {bob.SetupToken}, "password": {"hacked"}, "confirm": {"hacked"}}
	req = httptest.NewRequest(http.MethodPost, "/setup", strings.NewReader(dupForm.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Errorf("reused invite token for bob: got %d, want 404", rec.Code)
	}

	adminCookie := loginCookie(t, srv, "admin", "adminpass")

	// 5. Admin can access /admin and all docs
	for _, u := range []string{"/admin", "/Secret", "/images/secret.jpg"} {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, u, nil)
		req.AddCookie(adminCookie)
		srv.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Errorf("admin GET %s: got %d, want 200", u, rec.Code)
		}
	}

	// 6. Viewer (carol) sees ALL docs, PDFs, and images, but gets 403 on /admin
	for _, u := range []string{"/", "/Public", "/Secret", "/pdf/Secret", "/images/secret.jpg"} {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, u, nil)
		req.AddCookie(carolCookie)
		srv.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Errorf("viewer GET %s: got %d, want 200", u, rec.Code)
		}
	}
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/admin", nil)
	req.AddCookie(carolCookie)
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Errorf("viewer GET /admin: got %d, want 403", rec.Code)
	}

	// 7. Restricted user (bob) sees only Public.md and its assets
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/", nil)
	req.AddCookie(bobCookie)
	srv.ServeHTTP(rec, req)
	if !strings.Contains(rec.Body.String(), "Public Guide") || strings.Contains(rec.Body.String(), "Secret Guide") {
		t.Errorf("bob index filtering failed")
	}

	for _, tc := range []struct {
		url  string
		want int
	}{
		{"/Public", http.StatusOK},
		{"/pdf/Public", http.StatusOK},
		{"/images/public.jpg", http.StatusOK},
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

	// 8. Resetting bob's password immediately invalidates bob's session and issues a new invite token
	newToken, err := st.ClearPassword(bob.ID)
	if err != nil || newToken == "" || newToken == bob.SetupToken {
		t.Fatalf("ClearPassword failed to issue a fresh token: err=%v", err)
	}
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/Public", nil)
	req.AddCookie(bobCookie)
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusSeeOther || !strings.HasPrefix(rec.Header().Get("Location"), "/login") {
		t.Errorf("bob session should be invalidated after password reset, got %d", rec.Code)
	}

	// Bob can set a new password using the fresh invite token
	_ = setupPasswordCookie(t, srv, newToken, "bobnewpass")

	// 9. Admin resetting their own password is redirected straight to /setup?token=...
	resetForm := url.Values{"user_id": {"1"}}
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/admin/users/reset-password", strings.NewReader(resetForm.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(adminCookie)
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusSeeOther || !strings.HasPrefix(rec.Header().Get("Location"), "/setup?token=") {
		t.Fatalf("admin self password reset should redirect to /setup?token=..., got %d (%s)", rec.Code, rec.Header().Get("Location"))
	}
}
