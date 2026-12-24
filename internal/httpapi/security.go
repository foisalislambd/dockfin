package httpapi

import (
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strings"

	chimw "github.com/go-chi/chi/v5/middleware"
)

// contentSecurityPolicy is safe for the built dashboard and the web terminal.
// Scripts and connections stay on this origin. Styles allow the compiled CSS
// plus the inline rules xterm injects, and the Google font stylesheet the
// shell already loads. Workers may be blob URLs, which xterm uses.
func contentSecurityPolicy() string {
	return strings.Join([]string{
		"default-src 'self'",
		"script-src 'self'",
		"style-src 'self' 'unsafe-inline' https://fonts.googleapis.com",
		"font-src 'self' https://fonts.gstatic.com data:",
		"img-src 'self' data: blob:",
		"connect-src 'self'",
		"worker-src 'self' blob:",
		"manifest-src 'self'",
		"object-src 'none'",
		"base-uri 'self'",
		"form-action 'self'",
		"frame-ancestors 'self'",
	}, "; ")
}

func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "strict-origin-when-cross-origin")
		w.Header().Set("X-Frame-Options", "SAMEORIGIN")
		w.Header().Set("Content-Security-Policy", contentSecurityPolicy())
		// HSTS only on HTTPS responses (direct TLS or a proxy that
		// terminated it); browsers ignore the header over plain HTTP, so
		// a spoofed X-Forwarded-Proto cannot pin a domain to HTTPS.
		if r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https") {
			w.Header().Set("Strict-Transport-Security", "max-age=31536000")
		}
		next.ServeHTTP(w, r)
	})
}

// csrfOriginCheck blocks cross-origin mutations that carry the session
// cookie. SameSite=Lax withholds the cookie on cross-site POSTs, but a
// same-site attacker (a tenant app on a sibling subdomain of the panel
// domain) still gets it sent, and decodeJSON accepts an empty
// Content-Type, so a simple fetch with a typeless Blob body reached
// handlers. Bearer/webhook callers (no cookie) and safe methods pass;
// non-browser clients send no Origin and no Sec-Fetch-Site and pass.
// Configured CORS origins (e.g. the Vite dev server) and the instance
// public URL pass via corsAllowOrigin.
func (a *API) csrfOriginCheck(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet, http.MethodHead, http.MethodOptions:
			next.ServeHTTP(w, r)
			return
		}
		c, err := r.Cookie("dockfin_session")
		if err != nil || c.Value == "" {
			next.ServeHTTP(w, r)
			return
		}
		origin := strings.TrimSpace(r.Header.Get("Origin"))
		if origin != "" {
			if u, err := url.Parse(origin); err == nil && u.Host != "" &&
				strings.EqualFold(u.Host, r.Host) {
				next.ServeHTTP(w, r)
				return
			}
			if a.corsAllowOrigin(r, origin) {
				next.ServeHTTP(w, r)
				return
			}
			writeError(w, http.StatusForbidden, "cross-origin request blocked")
			return
		}
		// No Origin: browsers still send Sec-Fetch-Site on fetch/form
		// posts. same-site here means a sibling subdomain, not the panel.
		switch strings.ToLower(strings.TrimSpace(r.Header.Get("Sec-Fetch-Site"))) {
		case "cross-site", "same-site":
			writeError(w, http.StatusForbidden, "cross-origin request blocked")
			return
		}
		next.ServeHTTP(w, r)
	})
}

// recoverJSON turns panics into the same JSON error shape as the rest of the API.
// http.ErrAbortHandler is re-raised so a disconnected client stays a disconnect.
func recoverJSON(logger *slog.Logger) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			defer func() {
				rec := recover()
				if rec == nil {
					return
				}
				if rec == http.ErrAbortHandler {
					panic(rec)
				}
				if logger != nil {
					logger.Error("panic", "err", fmt.Sprint(rec), "path", r.URL.Path, "request_id", chimw.GetReqID(r.Context()))
				}
				writeError(w, http.StatusInternalServerError, "internal error")
			}()
			next.ServeHTTP(w, r)
		})
	}
}
