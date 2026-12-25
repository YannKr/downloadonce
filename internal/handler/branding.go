package handler

import (
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/YannKr/downloadonce/internal/auth"
	"github.com/YannKr/downloadonce/internal/db"
	"github.com/YannKr/downloadonce/internal/model"
	"github.com/go-chi/chi/v5"
)

var hexColorRegex = regexp.MustCompile(`^#[0-9a-fA-F]{6}$`)

// BrandingUpdate handles POST /settings/branding
func (h *Handler) BrandingUpdate(w http.ResponseWriter, r *http.Request) {
	accountID := auth.AccountFromContext(r.Context())

	color := strings.TrimSpace(r.FormValue("brand_color"))
	accent := strings.TrimSpace(r.FormValue("brand_accent"))
	name := strings.TrimSpace(r.FormValue("brand_name"))
	footer := r.FormValue("brand_footer")

	// Validate hex colors
	if color == "" {
		color = "#1a1a2e"
	}
	if !hexColorRegex.MatchString(color) {
		setFlash(w, "Invalid primary color format.")
		http.Redirect(w, r, "/settings", http.StatusSeeOther)
		return
	}
	if accent == "" {
		accent = "#4361ee"
	}
	if !hexColorRegex.MatchString(accent) {
		setFlash(w, "Invalid accent color format.")
		http.Redirect(w, r, "/settings", http.StatusSeeOther)
		return
	}

	if err := db.UpdateAccountBranding(h.DB, accountID, color, accent, name, footer); err != nil {
		slog.Error("update branding", "error", err)
		http.Error(w, "Internal error", 500)
		return
	}

	db.InsertAuditLog(h.DB, accountID, "branding_updated", "account", accountID, "", r.RemoteAddr)
	setFlash(w, "Branding settings saved.")
	http.Redirect(w, r, "/settings", http.StatusSeeOther)
}

// BrandingLogoUpload handles POST /settings/branding/logo
func (h *Handler) BrandingLogoUpload(w http.ResponseWriter, r *http.Request) {
	accountID := auth.AccountFromContext(r.Context())

	// The argument to ParseMultipartForm only limits what is kept in memory;
	// the rest spills to a temp file. Cap the body itself. The logo is held
	// to 500 KB below, and 1 MiB leaves room for the multipart framing.
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	if err := r.ParseMultipartForm(512 << 10); err != nil {
		setFlash(w, "File too large (max 500KB).")
		http.Redirect(w, r, "/settings", http.StatusSeeOther)
		return
	}

	file, header, err := r.FormFile("logo")
	if err != nil {
		setFlash(w, "No file selected.")
		http.Redirect(w, r, "/settings", http.StatusSeeOther)
		return
	}
	defer file.Close()

	if header.Size > 500*1024 {
		setFlash(w, "Logo file too large (max 500KB).")
		http.Redirect(w, r, "/settings", http.StatusSeeOther)
		return
	}

	// Validate MIME type
	ct := header.Header.Get("Content-Type")
	var ext string
	switch ct {
	case "image/png":
		ext = ".png"
	case "image/jpeg":
		ext = ".jpg"
	case "image/svg+xml":
		ext = ".svg"
	default:
		setFlash(w, "Unsupported logo format. Use PNG, JPEG, or SVG.")
		http.Redirect(w, r, "/settings", http.StatusSeeOther)
		return
	}

	// Save to data/branding/{account_id}/logo.{ext}
	brandDir := filepath.Join(h.Cfg.DataDir, "branding", accountID)
	if err := os.MkdirAll(brandDir, 0755); err != nil {
		slog.Error("create branding dir", "error", err)
		http.Error(w, "Internal error", 500)
		return
	}

	// Remove any existing logo first
	h.removeBrandLogo(accountID)

	logoPath := filepath.Join(brandDir, "logo"+ext)
	dst, err := os.Create(logoPath)
	if err != nil {
		slog.Error("create logo file", "error", err)
		http.Error(w, "Internal error", 500)
		return
	}
	if _, err := io.Copy(dst, file); err != nil {
		dst.Close()
		slog.Error("write logo file", "error", err)
		http.Error(w, "Internal error", 500)
		return
	}
	dst.Close()

	relPath := filepath.Join("branding", accountID, "logo"+ext)
	if err := db.UpdateAccountBrandLogo(h.DB, accountID, relPath); err != nil {
		slog.Error("update brand logo path", "error", err)
	}

	db.InsertAuditLog(h.DB, accountID, "logo_uploaded", "account", accountID, "", r.RemoteAddr)
	setFlash(w, "Logo uploaded.")
	http.Redirect(w, r, "/settings", http.StatusSeeOther)
}

// BrandingLogoDelete handles POST /settings/branding/logo/delete
func (h *Handler) BrandingLogoDelete(w http.ResponseWriter, r *http.Request) {
	accountID := auth.AccountFromContext(r.Context())
	h.removeBrandLogo(accountID)
	db.UpdateAccountBrandLogo(h.DB, accountID, "")
	db.InsertAuditLog(h.DB, accountID, "logo_deleted", "account", accountID, "", r.RemoteAddr)
	setFlash(w, "Logo removed.")
	http.Redirect(w, r, "/settings", http.StatusSeeOther)
}

func (h *Handler) removeBrandLogo(accountID string) {
	account, _ := db.GetAccountByID(h.DB, accountID)
	if account != nil && account.BrandLogoPath != "" {
		os.Remove(filepath.Join(h.Cfg.DataDir, account.BrandLogoPath))
	}
}

// ServeBrandLogo handles GET /branding/{accountID}/logo (public, no auth)
func (h *Handler) ServeBrandLogo(w http.ResponseWriter, r *http.Request) {
	accountID := chi.URLParam(r, "accountID")
	account, _ := db.GetAccountByID(h.DB, accountID)
	if account == nil || account.BrandLogoPath == "" {
		http.NotFound(w, r)
		return
	}

	logoPath := filepath.Join(h.Cfg.DataDir, account.BrandLogoPath)
	if _, err := os.Stat(logoPath); err != nil {
		http.NotFound(w, r)
		return
	}

	ext := filepath.Ext(logoPath)
	switch ext {
	case ".svg":
		w.Header().Set("Content-Type", "image/svg+xml")
		w.Header().Set("Content-Security-Policy", "default-src 'none'")
	case ".png":
		w.Header().Set("Content-Type", "image/png")
	case ".jpg", ".jpeg":
		w.Header().Set("Content-Type", "image/jpeg")
	}

	w.Header().Set("Cache-Control", "public, max-age=3600")
	http.ServeFile(w, r, logoPath)
}

// BuildBrandingData creates BrandingData for a download page from the campaign owner's account.
func BuildBrandingData(account *model.Account, campaign *model.Campaign) model.BrandingData {
	bd := model.BrandingData{
		Color:  "#1a1a2e",
		Accent: "#4361ee",
		Footer: "Powered by DownloadOnce",
	}
	if account == nil {
		return bd
	}
	if account.BrandColor != "" {
		bd.Color = account.BrandColor
	}
	if account.BrandAccent != "" {
		bd.Accent = account.BrandAccent
	}
	if account.BrandName != "" {
		bd.Name = account.BrandName
	} else {
		bd.Name = account.Name
	}
	if account.BrandFooter != "" {
		bd.Footer = account.BrandFooter
	}
	if account.BrandLogoPath != "" {
		bd.LogoURL = fmt.Sprintf("/branding/%s/logo", account.ID)
	}
	if campaign != nil && campaign.CampaignMessage != "" {
		bd.Message = campaign.CampaignMessage
	}
	return bd
}
