package web

import (
	"bytes"
	"encoding/base64"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"hexkey/internal/gitsync"
	"hexkey/internal/store"
)

type loginData struct {
	SiteName   string
	Theme      string
	NextTheme  string
	CurrentURL string
	Next       string
	Error      string
	StyleHash  string
}

type setupData struct {
	SiteName     string
	Theme        string
	NextTheme    string
	CurrentURL   string
	Username     string
	Token        string
	InvalidToken bool
	Error        string
	StyleHash    string
}

type adminData struct {
	SiteName      string
	Theme         string
	NextTheme     string
	CurrentURL    string
	StyleHash     string
	CurrentUser   *store.User
	Users         []store.User
	SelectedUser  *store.User
	InviteURL     string
	InviteExpires string
	Docs          []DocEntry
	GitRepoURL    string
	GitBranch     string
	HasGitToken   bool
	HasLogo       bool
	LastSync      string
	FlashMsg      string
	FlashErr      string
}

func (s *Server) handleLoginGet(w http.ResponseWriter, r *http.Request) {
	if s.store == nil || s.currentUser(r) != nil {
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	theme := currentTheme(r)
	data := loginData{
		SiteName:   s.currentSiteName(),
		Theme:      theme,
		NextTheme:  otherTheme(theme),
		CurrentURL: r.URL.RequestURI(),
		Next:       sanitizeNextURL(r.URL.Query().Get("next")),
		StyleHash:  s.styleHash,
	}
	execHTML(w, func(buf *bytes.Buffer) error { return s.loginTmpl.Execute(buf, data) }, http.StatusOK)
}

func (s *Server) handleLoginPost(w http.ResponseWriter, r *http.Request) {
	if s.store == nil {
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "Bad request", http.StatusBadRequest)
		return
	}

	username := strings.TrimSpace(r.FormValue("username"))
	password := r.FormValue("password")
	next := sanitizeNextURL(r.FormValue("next"))

	u, err := s.store.Authenticate(username, password)
	if err != nil {
		theme := currentTheme(r)
		data := loginData{
			SiteName:   s.currentSiteName(),
			Theme:      theme,
			NextTheme:  otherTheme(theme),
			CurrentURL: "/login",
			Next:       next,
			Error:      "Invalid username or password.",
			StyleHash:  s.styleHash,
		}
		execHTML(w, func(buf *bytes.Buffer) error { return s.loginTmpl.Execute(buf, data) }, http.StatusUnauthorized)
		return
	}

	s.auth.SetSession(w, r, u.ID)
	http.Redirect(w, r, next, http.StatusSeeOther)
}

func (s *Server) handleSetupGet(w http.ResponseWriter, r *http.Request) {
	if s.store == nil {
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	theme := currentTheme(r)
	token := strings.TrimSpace(r.URL.Query().Get("token"))
	u, err := s.store.GetUserBySetupToken(token)
	if err != nil {
		data := setupData{
			SiteName:     s.currentSiteName(),
			Theme:        theme,
			NextTheme:    otherTheme(theme),
			CurrentURL:   "/setup",
			InvalidToken: true,
			StyleHash:    s.styleHash,
		}
		execHTML(w, func(buf *bytes.Buffer) error { return s.setupTmpl.Execute(buf, data) }, http.StatusNotFound)
		return
	}
	data := setupData{
		SiteName:   s.currentSiteName(),
		Theme:      theme,
		NextTheme:  otherTheme(theme),
		CurrentURL: r.URL.RequestURI(),
		Username:   u.Username,
		Token:      token,
		StyleHash:  s.styleHash,
	}
	execHTML(w, func(buf *bytes.Buffer) error { return s.setupTmpl.Execute(buf, data) }, http.StatusOK)
}

func (s *Server) handleSetupPost(w http.ResponseWriter, r *http.Request) {
	if s.store == nil {
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "Bad request", http.StatusBadRequest)
		return
	}

	token := strings.TrimSpace(r.FormValue("token"))
	password := r.FormValue("password")
	confirm := r.FormValue("confirm")
	theme := currentTheme(r)

	pendingUser, err := s.store.GetUserBySetupToken(token)
	if err != nil {
		data := setupData{
			SiteName:     s.currentSiteName(),
			Theme:        theme,
			NextTheme:    otherTheme(theme),
			CurrentURL:   "/setup",
			InvalidToken: true,
			StyleHash:    s.styleHash,
		}
		execHTML(w, func(buf *bytes.Buffer) error { return s.setupTmpl.Execute(buf, data) }, http.StatusNotFound)
		return
	}

	renderErr := func(msg string, code int) {
		data := setupData{
			SiteName:   s.currentSiteName(),
			Theme:      theme,
			NextTheme:  otherTheme(theme),
			CurrentURL: "/setup?token=" + url.QueryEscape(token),
			Username:   pendingUser.Username,
			Token:      token,
			Error:      msg,
			StyleHash:  s.styleHash,
		}
		execHTML(w, func(buf *bytes.Buffer) error { return s.setupTmpl.Execute(buf, data) }, code)
	}

	if password != confirm {
		renderErr("Passwords do not match.", http.StatusBadRequest)
		return
	}

	u, err := s.store.SetInitialPasswordByToken(token, password)
	if err != nil {
		if errors.Is(err, store.ErrInvalidInviteToken) {
			data := setupData{
				SiteName:     s.currentSiteName(),
				Theme:        theme,
				NextTheme:    otherTheme(theme),
				CurrentURL:   "/setup",
				InvalidToken: true,
				StyleHash:    s.styleHash,
			}
			execHTML(w, func(buf *bytes.Buffer) error { return s.setupTmpl.Execute(buf, data) }, http.StatusNotFound)
			return
		}
		renderErr(err.Error(), http.StatusBadRequest)
		return
	}

	s.auth.SetSession(w, r, u.ID)
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request) {
	if s.auth != nil {
		s.auth.ClearSession(w)
	}
	http.Redirect(w, r, "/login", http.StatusSeeOther)
}

func (s *Server) requireAdmin(w http.ResponseWriter, r *http.Request) *store.User {
	if s.store == nil {
		http.NotFound(w, r)
		return nil
	}
	u := s.currentUser(r)
	if u == nil {
		http.Redirect(w, r, "/login?next="+url.QueryEscape(r.URL.RequestURI()), http.StatusSeeOther)
		return nil
	}
	if !u.IsAdmin() {
		s.renderError(w, http.StatusForbidden, "Forbidden", "Admin access is required.", currentTheme(r), r.URL.RequestURI(), u)
		return nil
	}
	return u
}

func (s *Server) handleAdminGet(w http.ResponseWriter, r *http.Request) {
	u := s.requireAdmin(w, r)
	if u == nil {
		return
	}

	users, _ := s.store.ListUsers()
	repoURL, _ := s.store.GetSetting("git_repo_url")
	branch, _ := s.store.GetSetting("git_branch")
	token, _ := s.store.GetSetting("git_token")
	logoB64, _ := s.store.GetSetting("pdf_logo")
	lastSync, _ := s.store.GetSetting("git_last_sync")

	var (
		selected      *store.User
		docs          []DocEntry
		inviteURL     string
		inviteExpires string
	)
	if uid, err := strconv.ParseInt(r.URL.Query().Get("user"), 10, 64); err == nil && uid > 0 {
		if su, err := s.store.GetUserByID(uid); err == nil {
			selected = su
			allowed := s.allowedDocSet(su)
			docs = s.listAllMarkdownDocs()
			for i := range docs {
				docs[i].Checked = su.CanViewAll() || allowed[docs[i].Path]
			}
			if su.HasValidInvite() {
				inviteURL = requestBaseURL(r) + "/setup?token=" + su.SetupToken
				inviteExpires = time.Unix(su.SetupExpiresAt, 0).UTC().Format("2006-01-02 15:04 UTC")
			}
		}
	}

	theme := currentTheme(r)
	data := adminData{
		SiteName:      s.currentSiteName(),
		Theme:         theme,
		NextTheme:     otherTheme(theme),
		CurrentURL:    r.URL.RequestURI(),
		StyleHash:     s.styleHash,
		CurrentUser:   u,
		Users:         users,
		SelectedUser:  selected,
		InviteURL:     inviteURL,
		InviteExpires: inviteExpires,
		Docs:          docs,
		GitRepoURL:    repoURL,
		GitBranch:     branch,
		HasGitToken:   token != "",
		HasLogo:       logoB64 != "",
		LastSync:      lastSync,
		FlashMsg:      r.URL.Query().Get("msg"),
		FlashErr:      r.URL.Query().Get("err"),
	}
	execHTML(w, func(buf *bytes.Buffer) error { return s.adminTmpl.Execute(buf, data) }, http.StatusOK)
}

func requestBaseURL(r *http.Request) string {
	host := strings.TrimSpace(r.Header.Get("X-Forwarded-Host"))
	if idx := strings.Index(host, ","); idx >= 0 {
		host = strings.TrimSpace(host[:idx])
	}
	if host == "" {
		host = strings.TrimSpace(r.Host)
	}
	if host == "" {
		return ""
	}
	scheme := "http"
	if r.TLS != nil ||
		strings.EqualFold(strings.TrimSpace(r.Header.Get("X-Forwarded-Proto")), "https") ||
		strings.EqualFold(strings.TrimSpace(r.Header.Get("X-Forwarded-Ssl")), "on") {
		scheme = "https"
	}
	return scheme + "://" + host
}

func (s *Server) handleAdminUserCreate(w http.ResponseWriter, r *http.Request) {
	if s.requireAdmin(w, r) == nil {
		return
	}
	if err := r.ParseForm(); err != nil {
		redirectAdmin(w, r, 0, "", "Invalid form data")
		return
	}
	created, err := s.store.CreateUser(r.FormValue("username"), strings.TrimSpace(r.FormValue("role")))
	if err != nil {
		redirectAdmin(w, r, 0, "", err.Error())
		return
	}
	redirectAdmin(w, r, created.ID, "User "+created.Username+" created. Share the invite link below so they can set their password.", "")
}

func (s *Server) handleAdminUserRole(w http.ResponseWriter, r *http.Request) {
	u := s.requireAdmin(w, r)
	if u == nil {
		return
	}
	if err := r.ParseForm(); err != nil {
		redirectAdmin(w, r, 0, "", "Invalid form data")
		return
	}
	uid, err := strconv.ParseInt(r.FormValue("user_id"), 10, 64)
	if err != nil {
		redirectAdmin(w, r, 0, "", "Invalid user")
		return
	}
	role := strings.TrimSpace(r.FormValue("role"))
	if uid == u.ID && role != store.RoleAdmin {
		redirectAdmin(w, r, uid, "", "Cannot remove admin role from your own account.")
		return
	}
	if err := s.store.UpdateRole(uid, role); err != nil {
		redirectAdmin(w, r, uid, "", err.Error())
		return
	}
	redirectAdmin(w, r, uid, "Role updated.", "")
}

func (s *Server) handleAdminUserResetPassword(w http.ResponseWriter, r *http.Request) {
	u := s.requireAdmin(w, r)
	if u == nil {
		return
	}
	if err := r.ParseForm(); err != nil {
		redirectAdmin(w, r, 0, "", "Invalid form data")
		return
	}
	uid, err := strconv.ParseInt(r.FormValue("user_id"), 10, 64)
	if err != nil {
		redirectAdmin(w, r, 0, "", "Invalid user")
		return
	}
	token, err := s.store.ClearPassword(uid)
	if err != nil {
		redirectAdmin(w, r, uid, "", err.Error())
		return
	}
	if uid == u.ID {
		s.auth.ClearSession(w)
		http.Redirect(w, r, "/setup?token="+url.QueryEscape(token), http.StatusSeeOther)
		return
	}
	redirectAdmin(w, r, uid, "Password cleared and a new invite link generated below.", "")
}

func (s *Server) handleAdminUserDelete(w http.ResponseWriter, r *http.Request) {
	u := s.requireAdmin(w, r)
	if u == nil {
		return
	}
	if err := r.ParseForm(); err != nil {
		redirectAdmin(w, r, 0, "", "Invalid form data")
		return
	}
	uid, err := strconv.ParseInt(r.FormValue("user_id"), 10, 64)
	if err != nil || uid == u.ID {
		redirectAdmin(w, r, 0, "", "Cannot delete your own active account.")
		return
	}
	if err := s.store.DeleteUser(uid); err != nil {
		redirectAdmin(w, r, 0, "", err.Error())
		return
	}
	redirectAdmin(w, r, 0, "User deleted.", "")
}

func (s *Server) handleAdminUserDocs(w http.ResponseWriter, r *http.Request) {
	if s.requireAdmin(w, r) == nil {
		return
	}
	if err := r.ParseForm(); err != nil {
		redirectAdmin(w, r, 0, "", "Invalid form data")
		return
	}
	uid, err := strconv.ParseInt(r.FormValue("user_id"), 10, 64)
	if err != nil {
		redirectAdmin(w, r, 0, "", "Invalid user")
		return
	}
	if err := s.store.SetAllowedDocs(uid, r.Form["docs"]); err != nil {
		redirectAdmin(w, r, uid, "", err.Error())
		return
	}
	redirectAdmin(w, r, uid, "Document permissions saved.", "")
}

func (s *Server) handleAdminGitSync(w http.ResponseWriter, r *http.Request) {
	if s.requireAdmin(w, r) == nil {
		return
	}
	if err := r.ParseForm(); err != nil {
		redirectAdmin(w, r, 0, "", "Invalid form data")
		return
	}

	repoURL := strings.TrimSpace(r.FormValue("repo_url"))
	branch := strings.TrimSpace(r.FormValue("branch"))
	newToken := strings.TrimSpace(r.FormValue("token"))
	clearToken := r.FormValue("clear_token") == "1"

	_ = s.store.SetSetting("git_repo_url", repoURL)
	_ = s.store.SetSetting("git_branch", branch)
	if clearToken {
		_ = s.store.SetSetting("git_token", "")
	} else if newToken != "" {
		_ = s.store.SetSetting("git_token", newToken)
	}

	token, _ := s.store.GetSetting("git_token")
	if s.syncer == nil {
		redirectAdmin(w, r, 0, "", "Git syncer not configured")
		return
	}

	summary, err := s.syncer.Sync(s.contentDir, gitsync.Config{
		RepoURL: repoURL,
		Branch:  branch,
		Token:   token,
	})
	if err != nil {
		redirectAdmin(w, r, 0, "", err.Error())
		return
	}
	if err := s.reopenRoot(); err != nil {
		redirectAdmin(w, r, 0, "", "Synced, but failed to reopen content dir: "+err.Error())
		return
	}

	_ = s.store.SetSetting("git_last_sync", summary+" at "+time.Now().Format("2006-01-02 15:04:05"))
	redirectAdmin(w, r, 0, "Repository synced: "+summary, "")
}

func (s *Server) handleAdminSettings(w http.ResponseWriter, r *http.Request) {
	if s.requireAdmin(w, r) == nil {
		return
	}
	if err := r.ParseMultipartForm(2 << 20); err != nil {
		if err := r.ParseForm(); err != nil {
			redirectAdmin(w, r, 0, "", "Invalid form data")
			return
		}
	}

	siteName := strings.TrimSpace(r.FormValue("site_name"))
	if err := s.store.SetSetting("site_name", siteName); err != nil {
		redirectAdmin(w, r, 0, "", err.Error())
		return
	}

	if r.FormValue("clear_logo") == "1" {
		_ = s.store.SetSetting("pdf_logo", "")
		if s.pdf != nil {
			_ = s.pdf.SetLogo(nil)
		}
	} else if f, _, err := r.FormFile("logo"); err == nil {
		defer f.Close()
		raw, err := io.ReadAll(io.LimitReader(f, 2<<20))
		if err != nil {
			redirectAdmin(w, r, 0, "", "Failed to read uploaded logo")
			return
		}
		if len(raw) > 0 {
			if s.pdf != nil {
				if err := s.pdf.SetLogo(raw); err != nil {
					redirectAdmin(w, r, 0, "", err.Error())
					return
				}
			}
			if err := s.store.SetSetting("pdf_logo", base64.StdEncoding.EncodeToString(raw)); err != nil {
				redirectAdmin(w, r, 0, "", err.Error())
				return
			}
		}
	}

	redirectAdmin(w, r, 0, "Site settings saved.", "")
}

func (s *Server) handleAdminLogo(w http.ResponseWriter, r *http.Request) {
	if s.requireAdmin(w, r) == nil {
		return
	}
	b64, err := s.store.GetSetting("pdf_logo")
	if err != nil || b64 == "" {
		http.NotFound(w, r)
		return
	}
	raw, err := base64.StdEncoding.DecodeString(b64)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", http.DetectContentType(raw))
	w.Header().Set("Cache-Control", "no-cache")
	_, _ = w.Write(raw)
}

func redirectAdmin(w http.ResponseWriter, r *http.Request, userID int64, msg, errMsg string) {
	q := url.Values{}
	if userID > 0 {
		q.Set("user", strconv.FormatInt(userID, 10))
	}
	if msg != "" {
		q.Set("msg", msg)
	}
	if errMsg != "" {
		q.Set("err", errMsg)
	}
	target := "/admin"
	if encoded := q.Encode(); encoded != "" {
		target += "?" + encoded
	}
	http.Redirect(w, r, target, http.StatusSeeOther)
}

func execHTML(w http.ResponseWriter, renderFn func(*bytes.Buffer) error, status int) {
	var buf bytes.Buffer
	if err := renderFn(&buf); err != nil {
		http.Error(w, "Template error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_, _ = w.Write(buf.Bytes())
}
