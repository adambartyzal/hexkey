package web

import (
	"bytes"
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

func (s *Server) handleLoginGet(w http.ResponseWriter, r *http.Request) {
	if s.store == nil {
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	if u := s.currentUser(r); u != nil {
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}

	theme := currentTheme(r)
	data := loginData{
		SiteName:   s.siteName,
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
			SiteName:   s.siteName,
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

func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request) {
	if s.auth != nil {
		s.auth.ClearSession(w)
	}
	http.Redirect(w, r, "/login", http.StatusSeeOther)
}

type adminData struct {
	SiteName     string
	Theme        string
	NextTheme    string
	CurrentURL   string
	StyleHash    string
	CurrentUser  *store.User
	Users        []store.User
	SelectedUser *store.User
	Docs         []DocEntry
	GitRepoURL   string
	GitBranch    string
	HasGitToken  bool
	LastSync     string
	FlashMsg     string
	FlashErr     string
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
	if !u.IsAdmin {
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
	lastSync, _ := s.store.GetSetting("git_last_sync")

	var selected *store.User
	var docs []DocEntry
	if uidStr := r.URL.Query().Get("user"); uidStr != "" {
		if uid, err := strconv.ParseInt(uidStr, 10, 64); err == nil {
			if su, err := s.store.GetUserByID(uid); err == nil {
				selected = su
				allowed := s.allowedDocSet(su)
				docs = s.listAllMarkdownDocs()
				for i := range docs {
					docs[i].Checked = su.IsAdmin || allowed[docs[i].Path]
				}
			}
		}
	}

	theme := currentTheme(r)
	data := adminData{
		SiteName:     s.siteName,
		Theme:        theme,
		NextTheme:    otherTheme(theme),
		CurrentURL:   r.URL.RequestURI(),
		StyleHash:    s.styleHash,
		CurrentUser:  u,
		Users:        users,
		SelectedUser: selected,
		Docs:         docs,
		GitRepoURL:   repoURL,
		GitBranch:    branch,
		HasGitToken:  token != "",
		LastSync:     lastSync,
		FlashMsg:     r.URL.Query().Get("msg"),
		FlashErr:     r.URL.Query().Get("err"),
	}
	execHTML(w, func(buf *bytes.Buffer) error { return s.adminTmpl.Execute(buf, data) }, http.StatusOK)
}

func (s *Server) handleAdminUserCreate(w http.ResponseWriter, r *http.Request) {
	if s.requireAdmin(w, r) == nil {
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Redirect(w, r, "/admin?err="+url.QueryEscape("Invalid form data"), http.StatusSeeOther)
		return
	}
	username := strings.TrimSpace(r.FormValue("username"))
	password := r.FormValue("password")
	isAdmin := r.FormValue("is_admin") == "1"

	created, err := s.store.CreateUser(username, password, isAdmin)
	if err != nil {
		http.Redirect(w, r, "/admin?err="+url.QueryEscape(err.Error()), http.StatusSeeOther)
		return
	}
	target := "/admin?msg=" + url.QueryEscape("User "+created.Username+" created.")
	if !created.IsAdmin {
		target = "/admin?user=" + strconv.FormatInt(created.ID, 10) + "&msg=" + url.QueryEscape("User "+created.Username+" created. Select allowed documents below.")
	}
	http.Redirect(w, r, target, http.StatusSeeOther)
}

func (s *Server) handleAdminUserPassword(w http.ResponseWriter, r *http.Request) {
	if s.requireAdmin(w, r) == nil {
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Redirect(w, r, "/admin?err="+url.QueryEscape("Invalid form data"), http.StatusSeeOther)
		return
	}
	uid, err := strconv.ParseInt(r.FormValue("user_id"), 10, 64)
	if err != nil {
		http.Redirect(w, r, "/admin?err="+url.QueryEscape("Invalid user"), http.StatusSeeOther)
		return
	}
	if err := s.store.UpdatePassword(uid, r.FormValue("password")); err != nil {
		http.Redirect(w, r, "/admin?user="+strconv.FormatInt(uid, 10)+"&err="+url.QueryEscape(err.Error()), http.StatusSeeOther)
		return
	}
	http.Redirect(w, r, "/admin?user="+strconv.FormatInt(uid, 10)+"&msg="+url.QueryEscape("Password updated."), http.StatusSeeOther)
}

func (s *Server) handleAdminUserDelete(w http.ResponseWriter, r *http.Request) {
	u := s.requireAdmin(w, r)
	if u == nil {
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Redirect(w, r, "/admin?err="+url.QueryEscape("Invalid form data"), http.StatusSeeOther)
		return
	}
	uid, err := strconv.ParseInt(r.FormValue("user_id"), 10, 64)
	if err != nil || uid == u.ID {
		http.Redirect(w, r, "/admin?err="+url.QueryEscape("Cannot delete your own active account."), http.StatusSeeOther)
		return
	}
	if err := s.store.DeleteUser(uid); err != nil {
		http.Redirect(w, r, "/admin?err="+url.QueryEscape(err.Error()), http.StatusSeeOther)
		return
	}
	http.Redirect(w, r, "/admin?msg="+url.QueryEscape("User deleted."), http.StatusSeeOther)
}

func (s *Server) handleAdminUserDocs(w http.ResponseWriter, r *http.Request) {
	if s.requireAdmin(w, r) == nil {
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Redirect(w, r, "/admin?err="+url.QueryEscape("Invalid form data"), http.StatusSeeOther)
		return
	}
	uid, err := strconv.ParseInt(r.FormValue("user_id"), 10, 64)
	if err != nil {
		http.Redirect(w, r, "/admin?err="+url.QueryEscape("Invalid user"), http.StatusSeeOther)
		return
	}
	selectedDocs := r.Form["docs"]
	if err := s.store.SetAllowedDocs(uid, selectedDocs); err != nil {
		http.Redirect(w, r, "/admin?user="+strconv.FormatInt(uid, 10)+"&err="+url.QueryEscape(err.Error()), http.StatusSeeOther)
		return
	}
	http.Redirect(w, r, "/admin?user="+strconv.FormatInt(uid, 10)+"&msg="+url.QueryEscape("Document permissions saved."), http.StatusSeeOther)
}

func (s *Server) handleAdminGitSync(w http.ResponseWriter, r *http.Request) {
	if s.requireAdmin(w, r) == nil {
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Redirect(w, r, "/admin?err="+url.QueryEscape("Invalid form data"), http.StatusSeeOther)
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
		http.Redirect(w, r, "/admin?err="+url.QueryEscape("Git syncer not configured"), http.StatusSeeOther)
		return
	}

	summary, err := s.syncer.Sync(s.contentDir, gitsync.Config{
		RepoURL: repoURL,
		Branch:  branch,
		Token:   token,
	})
	if err != nil {
		http.Redirect(w, r, "/admin?err="+url.QueryEscape(err.Error()), http.StatusSeeOther)
		return
	}

	if err := s.reopenRoot(); err != nil {
		http.Redirect(w, r, "/admin?err="+url.QueryEscape("Synced, but failed to reopen content dir: "+err.Error()), http.StatusSeeOther)
		return
	}

	stamp := summary + " at " + time.Now().Format("2006-01-02 15:04:05")
	_ = s.store.SetSetting("git_last_sync", stamp)
	http.Redirect(w, r, "/admin?msg="+url.QueryEscape("Repository synced: "+summary), http.StatusSeeOther)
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
