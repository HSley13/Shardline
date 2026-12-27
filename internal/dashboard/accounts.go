package dashboard

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"strings"

	"github.com/HSley13/shardline/internal/auth"
)

const cookieName = "shardline_session"

type userKey struct{}

func userFrom(r *http.Request) string {
	u, _ := r.Context().Value(userKey{}).(string)
	return u
}

// requireUser lets a request through only with a valid session cookie.
func (h *handler) requireUser(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if c, err := r.Cookie(cookieName); err == nil {
			if u, ok := h.opts.Auth.User(c.Value); ok {
				next(w, r.WithContext(context.WithValue(r.Context(), userKey{}, u)))
				return
			}
		}
		writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "sign in required", "inviteRequired": h.opts.Auth.InviteRequired()})
	}
}

// me tells the page whether it is signed in, and whether registering needs
// an invite code.
func (h *handler) me(w http.ResponseWriter, r *http.Request) {
	invite := h.opts.Auth.InviteRequired()
	if c, err := r.Cookie(cookieName); err == nil {
		if u, ok := h.opts.Auth.User(c.Value); ok {
			writeJSON(w, http.StatusOK, map[string]any{"user": u, "inviteRequired": invite})
			return
		}
	}
	writeJSON(w, http.StatusUnauthorized, map[string]any{"inviteRequired": invite})
}

func (h *handler) register(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Username string `json:"username"`
		Password string `json:"password"`
		Invite   string `json:"invite"`
		Consent  bool   `json:"consent"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	token, err := h.opts.Auth.Register(req.Username, req.Password, req.Invite, req.Consent)
	if err != nil {
		code := http.StatusBadRequest
		switch {
		case errors.Is(err, auth.ErrTaken):
			code = http.StatusConflict
		case errors.Is(err, auth.ErrInvite):
			code = http.StatusForbidden
		case errors.Is(err, auth.ErrFull):
			code = http.StatusServiceUnavailable
		}
		writeJSON(w, code, map[string]string{"error": err.Error()})
		return
	}
	setSession(w, r, token)
	u, _ := h.opts.Auth.User(token)
	writeJSON(w, http.StatusOK, map[string]string{"user": u})
}

func (h *handler) login(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	token, err := h.opts.Auth.Login(req.Username, req.Password, clientIP(r))
	if err != nil {
		code := http.StatusUnauthorized
		if errors.Is(err, auth.ErrThrottled) {
			code = http.StatusTooManyRequests
		}
		writeJSON(w, code, map[string]string{"error": err.Error()})
		return
	}
	setSession(w, r, token)
	u, _ := h.opts.Auth.User(token)
	writeJSON(w, http.StatusOK, map[string]string{"user": u})
}

func (h *handler) logout(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie(cookieName); err == nil {
		h.opts.Auth.Logout(c.Value)
	}
	clearSession(w, r)
	w.WriteHeader(http.StatusNoContent)
}

// deleteAccount removes the signed-in account after re-checking its password.
func (h *handler) deleteAccount(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Password string `json:"password"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	c, _ := r.Cookie(cookieName) // present: requireUser checked it
	if err := h.opts.Auth.Delete(c.Value, req.Password); err != nil {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": err.Error()})
		return
	}
	clearSession(w, r)
	w.WriteHeader(http.StatusNoContent)
}

// healthz is public and carries no personal data; launch scripts and health
// checks use it to see that the coordinator is up.
func (h *handler) healthz(w http.ResponseWriter, r *http.Request) {
	st := h.src.State()
	writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "standby": st.Standby, "jobsCompleted": st.JobsCompleted})
}

func setSession(w http.ResponseWriter, r *http.Request, token string) {
	http.SetCookie(w, &http.Cookie{
		Name:     cookieName,
		Value:    token,
		Path:     "/",
		MaxAge:   int(auth.DefaultSessionTTL.Seconds()),
		HttpOnly: true,                    // not readable by page scripts
		Secure:   isHTTPS(r),              // HTTPS-only behind the tunnel
		SameSite: http.SameSiteStrictMode, // never sent on cross-site requests
	})
}

func clearSession(w http.ResponseWriter, r *http.Request) {
	http.SetCookie(w, &http.Cookie{Name: cookieName, Value: "", Path: "/", MaxAge: -1, HttpOnly: true, Secure: isHTTPS(r), SameSite: http.SameSiteStrictMode})
}

func isHTTPS(r *http.Request) bool {
	return r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https")
}

// clientIP identifies the caller for sign-in throttling. Behind Cloudflare
// the visitor's address arrives in CF-Connecting-IP.
func clientIP(r *http.Request) string {
	if ip := r.Header.Get("CF-Connecting-IP"); ip != "" {
		return ip
	}
	if fwd := r.Header.Get("X-Forwarded-For"); fwd != "" {
		return strings.TrimSpace(strings.Split(fwd, ",")[0])
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

// decodeJSON reads a small JSON body. Requiring application/json means a
// cross-site form post cannot reach these endpoints.
func decodeJSON(w http.ResponseWriter, r *http.Request, v any) bool {
	if r.Header.Get("Content-Type") != "application/json" {
		http.Error(w, "content type must be application/json", http.StatusUnsupportedMediaType)
		return false
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(v); err != nil {
		http.Error(w, "bad request: "+err.Error(), http.StatusBadRequest)
		return false
	}
	return true
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(v)
}
