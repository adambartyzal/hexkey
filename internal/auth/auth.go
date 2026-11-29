package auth

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
)

const (
	sessionCookieName = "hexkey_session"
	sessionDuration   = 7 * 24 * time.Hour
)

// Manager signs and verifies HMAC-SHA256 session cookies.
type Manager struct {
	secret []byte
}

// NewManager creates a session Manager using the given HMAC secret key.
func NewManager(secret []byte) *Manager {
	cp := make([]byte, len(secret))
	copy(cp, secret)
	return &Manager{secret: cp}
}

// SetSession writes a signed session cookie for userID.
func (m *Manager) SetSession(w http.ResponseWriter, r *http.Request, userID int64) {
	exp := time.Now().Add(sessionDuration).Unix()
	payload := fmt.Sprintf("%d:%d", userID, exp)
	token := payload + "." + m.sign(payload)

	secure := r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https")
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookieName,
		Value:    token,
		Path:     "/",
		MaxAge:   int(sessionDuration.Seconds()),
		HttpOnly: true,
		Secure:   secure,
		SameSite: http.SameSiteLaxMode,
	})
}

// ClearSession expires the session cookie.
func (m *Manager) ClearSession(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookieName,
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
	})
}

// VerifySession extracts and validates the userID from the request's session cookie.
func (m *Manager) VerifySession(r *http.Request) (int64, bool) {
	c, err := r.Cookie(sessionCookieName)
	if err != nil || c.Value == "" {
		return 0, false
	}

	parts := strings.Split(c.Value, ".")
	if len(parts) != 2 {
		return 0, false
	}
	payload, sigHex := parts[0], parts[1]

	expectedHex := m.sign(payload)
	if !hmac.Equal([]byte(sigHex), []byte(expectedHex)) {
		return 0, false
	}

	fields := strings.Split(payload, ":")
	if len(fields) != 2 {
		return 0, false
	}
	userID, err1 := strconv.ParseInt(fields[0], 10, 64)
	exp, err2 := strconv.ParseInt(fields[1], 10, 64)
	if err1 != nil || err2 != nil || userID <= 0 {
		return 0, false
	}
	if time.Now().Unix() > exp {
		return 0, false
	}
	return userID, true
}

func (m *Manager) sign(payload string) string {
	mac := hmac.New(sha256.New, m.secret)
	mac.Write([]byte(payload))
	return hex.EncodeToString(mac.Sum(nil))
}
