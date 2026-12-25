package handler

import (
	"log/slog"
	"net/http"
	"net/url"
	"strings"

	"github.com/gorilla/csrf"
)

// csrfMiddleware protects every form post with a token and an Origin check.
//
// gorilla/csrf compares the browser's Origin with the request's own scheme and
// Host. Two things about this server have to be told to it:
//
//   - The scheme. TLS normally ends at a reverse proxy, so the scheme comes
//     from BASE_URL. Without PlaintextHTTPRequest the library assumes https
//     and refuses every form on an http:// site.
//   - The host. A proxy that does not pass the Host header on makes the
//     request look as if it were for 127.0.0.1. When the Origin is exactly
//     BASE_URL the form came from this site, so the check runs against that
//     host. csrf.TrustedOrigins is not used for this because it ignores the
//     scheme, and would accept http://host on an https:// site.
//
// Requests with a Bearer API key skip the check: a browser never attaches one
// by itself.
func (h *Handler) csrfMiddleware() func(http.Handler) http.Handler {
	base, err := url.Parse(h.Cfg.BaseURL)
	if err != nil {
		base = &url.URL{}
	}
	https := strings.EqualFold(base.Scheme, "https")
	baseOrigin := strings.ToLower(base.Scheme + "://" + base.Host)

	protect := csrf.Protect(
		[]byte(h.Cfg.SessionSecret),
		csrf.Secure(https),
		csrf.Path("/"),
		csrf.SameSite(csrf.SameSiteLaxMode),
		csrf.ErrorHandler(http.HandlerFunc(h.csrfFailed)),
	)

	return func(next http.Handler) http.Handler {
		protected := protect(next)
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.HasPrefix(r.Header.Get("Authorization"), "Bearer do_") {
				next.ServeHTTP(w, r)
				return
			}
			if !https {
				r = csrf.PlaintextHTTPRequest(r)
			}
			if base.Host != "" && strings.ToLower(r.Header.Get("Origin")) == baseOrigin {
				r2 := new(http.Request)
				*r2 = *r
				r2.Host = base.Host
				r = r2
			}
			protected.ServeHTTP(w, r)
		})
	}
}

// csrfFailed answers a refused form post. The usual cause on a new install is
// a BASE_URL that differs from the address in the browser, so it says so.
func (h *Handler) csrfFailed(w http.ResponseWriter, r *http.Request) {
	reason := csrf.FailureReason(r)
	slog.Warn("form refused", "reason", reason, "path", r.URL.Path,
		"origin", r.Header.Get("Origin"), "host", r.Host, "base_url", h.Cfg.BaseURL)

	msg := "This form has expired. Go back, reload the page and try again."
	switch reason {
	case csrf.ErrBadOrigin, csrf.ErrBadReferer, csrf.ErrNoReferer:
		msg = "This form was refused because it was not sent from " + h.Cfg.BaseURL + ".\n\n" +
			"Open the site at that address. If you run this server and the address is wrong, set BASE_URL to the one people use and restart."
	}
	http.Error(w, msg, http.StatusForbidden)
}
