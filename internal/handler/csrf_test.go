package handler

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"github.com/YannKr/downloadonce/internal/config"
	"github.com/gorilla/csrf"
)

// TestFormPosts sends a form the way a browser does: it loads the page, keeps
// the cookie, and posts the token with an Origin header.
func TestFormPosts(t *testing.T) {
	tests := []struct {
		name    string
		baseURL string
		host    string // Host the server sees
		origin  string
		noToken bool
		want    int
	}{
		{"http install", "http://localhost:8080", "localhost:8080", "http://localhost:8080", false, 200},
		{"http by another address of the same server", "http://localhost:8080", "192.168.1.5:8080", "http://192.168.1.5:8080", false, 200},
		{"https behind a proxy that keeps Host", "https://dl.example.com", "dl.example.com", "https://dl.example.com", false, 200},
		{"https behind a proxy that drops Host", "https://dl.example.com", "127.0.0.1:8080", "https://dl.example.com", false, 200},
		{"BASE_URL with a trailing slash", "https://dl.example.com/", "127.0.0.1:8080", "https://dl.example.com", false, 200},

		{"other site", "https://dl.example.com", "dl.example.com", "https://evil.example", false, 403},
		{"other site over http", "http://localhost:8080", "localhost:8080", "http://evil.example", false, 403},
		{"cleartext origin on an https site", "https://dl.example.com", "dl.example.com", "http://dl.example.com", false, 403},
		{"cleartext origin, proxy drops Host", "https://dl.example.com", "127.0.0.1:8080", "http://dl.example.com", false, 403},
		{"other port", "http://localhost:8080", "localhost:8080", "http://localhost:9090", false, 403},
		{"opaque origin", "https://dl.example.com", "dl.example.com", "null", false, 403},
		{"no origin and no referer on https", "https://dl.example.com", "dl.example.com", "", false, 403},
		{"no token", "https://dl.example.com", "dl.example.com", "https://dl.example.com", true, 403},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := &Handler{Cfg: &config.Config{BaseURL: tt.baseURL, SessionSecret: strings.Repeat("s", 32)}}
			srv := h.csrfMiddleware()(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Write([]byte(csrf.TemplateField(r)))
			}))

			get := httptest.NewRequest(http.MethodGet, "/setup", nil)
			get.Host = tt.host
			page := httptest.NewRecorder()
			srv.ServeHTTP(page, get)
			m := regexp.MustCompile(`value="([^"]+)"`).FindStringSubmatch(page.Body.String())
			if m == nil {
				t.Fatalf("no token in page: %s", page.Body)
			}

			form := url.Values{}
			if !tt.noToken {
				form.Set("gorilla.csrf.Token", strings.ReplaceAll(m[1], "&#43;", "+"))
			}
			post := httptest.NewRequest(http.MethodPost, "/setup", strings.NewReader(form.Encode()))
			post.Host = tt.host
			post.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			if tt.origin != "" {
				post.Header.Set("Origin", tt.origin)
			}
			for _, c := range page.Result().Cookies() {
				post.AddCookie(c)
			}
			rec := httptest.NewRecorder()
			srv.ServeHTTP(rec, post)
			if rec.Code != tt.want {
				t.Fatalf("status = %d, want %d: %s", rec.Code, tt.want, rec.Body)
			}
		})
	}
}
