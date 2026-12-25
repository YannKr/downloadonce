package handler

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"fmt"
	"html/template"
	"io/fs"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/YannKr/downloadonce/internal/auth"
	"github.com/YannKr/downloadonce/internal/config"
	"github.com/YannKr/downloadonce/internal/db"
	"github.com/YannKr/downloadonce/internal/diskstat"
	"github.com/YannKr/downloadonce/internal/email"
	"github.com/YannKr/downloadonce/internal/sse"
	"github.com/YannKr/downloadonce/internal/watermark"
	"github.com/YannKr/downloadonce/internal/webhook"
	"github.com/gorilla/csrf"
)

// maxMultipartMemory caps what ParseMultipartForm keeps in RAM. Anything
// larger spills to a temp file. The total request size is capped separately
// with http.MaxBytesReader and MAX_UPLOAD_BYTES.
const maxMultipartMemory = 32 << 20 // 32 MiB

// ownedRecipientIDs drops any recipient that ownerID does not own. Recipient
// IDs arrive from form posts and JSON bodies, so binding one to a campaign or
// a group without this check attaches another account's contact and exposes
// its name and email through the token and member lists.
func (h *Handler) ownedRecipientIDs(ids []string, ownerID string) []string {
	owned := make([]string, 0, len(ids))
	for _, rid := range ids {
		rec, err := db.GetRecipient(h.DB, rid)
		if err != nil || rec == nil || rec.AccountID != ownerID {
			continue
		}
		owned = append(owned, rid)
	}
	return owned
}

type Handler struct {
	DB        *sql.DB
	Cfg       *config.Config
	Mailer    *email.Mailer
	Webhook   *webhook.Dispatcher
	SSE       *sse.Hub
	DiskCache *diskstat.Cache
	templates map[string]*template.Template
}

func New(database *sql.DB, cfg *config.Config, templateFS fs.FS, mailer *email.Mailer, webhookDispatcher *webhook.Dispatcher, sseHub *sse.Hub) *Handler {
	funcMap := template.FuncMap{
		"toInt64": func(v uint64) int64 {
			return int64(v)
		},
		"downloadURL": func(tokenID string) string {
			return cfg.BaseURL + "/d/" + tokenID
		},
		"formatTime": func(t time.Time) string {
			if t.IsZero() {
				return ""
			}
			return t.Format("2006-01-02 15:04 UTC")
		},
		"formatTimePtr": func(t *time.Time) string {
			if t == nil {
				return ""
			}
			return t.Format("2006-01-02 15:04 UTC")
		},
		"formatBytes": func(b int64) string {
			switch {
			case b >= 1<<30:
				return fmt.Sprintf("%.1f GB", float64(b)/float64(1<<30))
			case b >= 1<<20:
				return fmt.Sprintf("%.1f MB", float64(b)/float64(1<<20))
			case b >= 1<<10:
				return fmt.Sprintf("%.1f KB", float64(b)/float64(1<<10))
			default:
				return fmt.Sprintf("%d B", b)
			}
		},
		"formatDuration": func(s *float64) string {
			if s == nil {
				return ""
			}
			d := time.Duration(*s * float64(time.Second))
			h := int(d.Hours())
			m := int(d.Minutes()) % 60
			sec := int(d.Seconds()) % 60
			if h > 0 {
				return fmt.Sprintf("%dh%02dm%02ds", h, m, sec)
			}
			return fmt.Sprintf("%dm%02ds", m, sec)
		},
		"shortenID": func(id string) string {
			if len(id) > 8 {
				return id[:8]
			}
			return id
		},
		"pct": func(a, b int) int {
			if b == 0 {
				return 0
			}
			return (a * 100) / b
		},
		"derefInt": func(p *int) int {
			if p == nil {
				return 0
			}
			return *p
		},
		"derefInt64": func(p *int64) int64 {
			if p == nil {
				return 0
			}
			return *p
		},
		"isNil": func(v interface{}) bool {
			return v == nil
		},
		"inc": func(i int) int {
			return i + 1
		},
		"copyID": watermark.CopyID,
		"stateBadge": func(state string) template.HTML {
			class := "badge"
			switch state {
			case "DRAFT":
				class += " badge-gray"
			case "PROCESSING":
				class += " badge-yellow"
			case "READY", "ACTIVE":
				class += " badge-green"
			case "PARTIAL":
				class += " badge-yellow"
			case "EXPIRED", "CONSUMED", "FAILED":
				class += " badge-red"
			case "ARCHIVED":
				class += " badge-gray"
			case "PENDING":
				class += " badge-blue"
			}
			return template.HTML(fmt.Sprintf(`<span class="%s">%s</span>`, class, state))
		},
	}

	// Parse layout template as the base
	layoutTmpl := template.Must(
		template.New("layout.html").Funcs(funcMap).ParseFS(templateFS, "layout.html"),
	)

	// Build per-page template sets: clone layout + parse page
	templates := make(map[string]*template.Template)
	entries, err := fs.ReadDir(templateFS, ".")
	if err != nil {
		panic("read template dir: " + err.Error())
	}
	for _, e := range entries {
		name := e.Name()
		if name == "layout.html" || e.IsDir() {
			continue
		}
		t := template.Must(template.Must(layoutTmpl.Clone()).ParseFS(templateFS, name))
		templates[name] = t
	}

	return &Handler{
		DB:        database,
		Cfg:       cfg,
		Mailer:    mailer,
		Webhook:   webhookDispatcher,
		SSE:       sseHub,
		templates: templates,
	}
}

type PageData struct {
	Title         string
	Authenticated bool
	IsAdmin       bool
	UserName      string
	Flash         string
	Error         string
	CSRFField     template.HTML
	CSRFToken     string
	DiskWarning   int
	DiskWarnMsg   string
	Data          interface{}
}

func (h *Handler) render(w http.ResponseWriter, r *http.Request, name string, data PageData) {
	t, ok := h.templates[name]
	if !ok {
		slog.Error("template not found", "name", name)
		http.Error(w, "Internal server error", http.StatusInternalServerError)
		return
	}
	if r != nil {
		data.CSRFField = csrf.TemplateField(r)
		data.CSRFToken = csrf.Token(r)
		if data.Flash == "" {
			data.Flash = getFlash(w, r)
		}
	}
	if h.DiskCache != nil && data.IsAdmin {
		stats := h.DiskCache.Get()
		data.DiskWarning = stats.WarningLevel(
			h.Cfg.DiskWarnYellowPct,
			h.Cfg.DiskWarnRedPct,
			h.Cfg.DiskWarnBlockPct,
		)
		if data.DiskWarning > 0 {
			pct := stats.PctFree()
			switch data.DiskWarning {
			case diskstat.WarnYellow:
				data.DiskWarnMsg = fmt.Sprintf("%.1f%% free — running low", pct)
			case diskstat.WarnRed:
				data.DiskWarnMsg = fmt.Sprintf("%.1f%% free — critically low", pct)
			case diskstat.WarnBlock:
				data.DiskWarnMsg = fmt.Sprintf("%.1f%% free — disk full, new publishes blocked", pct)
			}
		}
	}
	// Into a buffer first, so a template error gives an error page rather than
	// half a page with status 200.
	var page bytes.Buffer
	if err := t.ExecuteTemplate(&page, "layout.html", data); err != nil {
		slog.Error("render template", "name", name, "error", err)
		http.Error(w, "Internal server error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	page.WriteTo(w)
}

func (h *Handler) renderAuth(w http.ResponseWriter, r *http.Request, name, title string, data interface{}) {
	h.render(w, r, name, PageData{
		Title:         title,
		Authenticated: true,
		IsAdmin:       auth.IsAdmin(r.Context()),
		UserName:      auth.NameFromContext(r.Context()),
		Data:          data,
	})
}

func renderJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(v); err != nil {
		slog.Error("renderJSON encode", "error", err)
	}
}

func renderJSONError(w http.ResponseWriter, status int, code, message string) {
	renderJSON(w, status, map[string]string{"error": message, "code": code})
}

type paginatedResult struct {
	Data    any `json:"data"`
	Total   int `json:"total"`
	Page    int `json:"page"`
	PerPage int `json:"per_page"`
}

func paginate(r *http.Request) (page, perPage int) {
	page, _ = strconv.Atoi(r.URL.Query().Get("page"))
	if page < 1 {
		page = 1
	}
	perPage, _ = strconv.Atoi(r.URL.Query().Get("per_page"))
	if perPage < 1 {
		perPage = 50
	}
	if perPage > 200 {
		perPage = 200
	}
	return
}

func setFlash(w http.ResponseWriter, message string) {
	http.SetCookie(w, &http.Cookie{
		Name:     "downloadonce_flash",
		Value:    url.QueryEscape(message), // cookies cannot hold quotes or non-ASCII text
		Path:     "/",
		MaxAge:   10,
		HttpOnly: true,
	})
}

func getFlash(w http.ResponseWriter, r *http.Request) string {
	c, err := r.Cookie("downloadonce_flash")
	if err != nil {
		return ""
	}
	// Clear the cookie
	http.SetCookie(w, &http.Cookie{
		Name:     "downloadonce_flash",
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		HttpOnly: true,
	})
	message, err := url.QueryUnescape(c.Value)
	if err != nil {
		return ""
	}
	return message
}
