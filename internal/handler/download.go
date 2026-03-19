package handler

import (
	"archive/zip"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/YannKr/downloadonce/internal/db"
	"github.com/YannKr/downloadonce/internal/model"
	"github.com/YannKr/downloadonce/internal/watermark"
)

type downloadPageData struct {
	Campaign  *model.Campaign
	Asset     *model.Asset   // primary/single asset (backward compat)
	Assets    []model.Asset  // all campaign assets
	Recipient *model.Recipient
	Token     *model.DownloadToken
	BaseURL   string
	Branding  model.BrandingData
}

func (h *Handler) DownloadPage(w http.ResponseWriter, r *http.Request) {
	tokenStr := chi.URLParam(r, "token")
	if _, err := uuid.Parse(tokenStr); err != nil {
		h.render(w, r, "download_expired.html", PageData{Title: "Not Found"})
		return
	}

	token, err := db.GetToken(h.DB, tokenStr)
	if err != nil || token == nil {
		h.render(w, r, "download_expired.html", PageData{Title: "Not Found"})
		return
	}

	switch token.State {
	case "PENDING":
		// On-demand watermarking: enqueue jobs if not already running
		campaign, _ := db.GetCampaign(h.DB, token.CampaignID)
		if campaign == nil || campaign.State == "DRAFT" {
			h.render(w, r, "download_preparing.html", PageData{
				Title: "Not Ready",
				Data:  map[string]interface{}{"TokenID": token.ID, "Progress": 0},
			})
			return
		}

		// Enqueue jobs for all campaign assets
		assets, _ := db.ListCampaignAssets(h.DB, token.CampaignID)
		if len(assets) == 0 {
			asset, _ := db.GetAsset(h.DB, campaign.AssetID)
			if asset == nil {
				h.render(w, r, "download_expired.html", PageData{Title: "Error"})
				return
			}
			assets = []model.Asset{*asset}
		}

		for _, asset := range assets {
			jobType := watermark.JobTypeForAsset(asset.AssetType)
			job := &model.Job{
				ID:         uuid.New().String(),
				JobType:    jobType,
				CampaignID: token.CampaignID,
				TokenID:    token.ID,
				AssetID:    asset.ID,
			}
			if _, err := db.EnqueueJobIfNotExists(h.DB, job); err != nil {
				slog.Error("enqueue on-demand job", "error", err, "token", token.ID, "asset", asset.ID)
			}
		}

		// Get current job progress
		progress := 0
		existingJob, _ := db.GetJobByToken(h.DB, token.ID)
		if existingJob != nil {
			progress = existingJob.Progress
		}

		h.render(w, r, "download_preparing.html", PageData{
			Title: "Preparing",
			Data:  map[string]interface{}{"TokenID": token.ID, "Progress": progress},
		})
		return
	case "CONSUMED":
		h.render(w, r, "download_expired.html", PageData{Title: "Link Used"})
		return
	case "EXPIRED":
		h.render(w, r, "download_expired.html", PageData{Title: "Link Expired"})
		return
	}

	// Check expiry
	if token.ExpiresAt != nil && token.ExpiresAt.Before(time.Now()) {
		db.ExpireToken(h.DB, token.ID)
		h.render(w, r, "download_expired.html", PageData{Title: "Link Expired"})
		return
	}

	campaign, _ := db.GetCampaign(h.DB, token.CampaignID)

	// Enforce access controls (IP allowlist, time window, password, OTP)
	if result := h.checkAccessControls(r, token, campaign); result != nil {
		h.render(w, r, result.ShowPage, PageData{
			Title: "Access Restricted",
			Data:  result.PageData,
		})
		return
	}

	recipient, _ := db.GetRecipient(h.DB, token.RecipientID)

	// Load campaign assets
	assets, _ := db.ListCampaignAssets(h.DB, token.CampaignID)
	var primaryAsset *model.Asset
	if len(assets) > 0 {
		primaryAsset = &assets[0]
	} else {
		a, _ := db.GetAsset(h.DB, campaign.AssetID)
		primaryAsset = a
		if a != nil {
			assets = []model.Asset{*a}
		}
	}

	// Load branding from campaign owner's account
	owner, _ := db.GetAccountByID(h.DB, campaign.AccountID)
	branding := BuildBrandingData(owner, campaign)

	h.render(w, r, "download.html", PageData{
		Title: campaign.Name,
		Data: downloadPageData{
			Campaign:  campaign,
			Asset:     primaryAsset,
			Assets:    assets,
			Recipient: recipient,
			Token:     token,
			BaseURL:   h.Cfg.BaseURL,
			Branding:  branding,
		},
	})
}

// DownloadFile serves the watermarked file for a token.
// For single-asset campaigns, serves the single file.
// For multi-asset campaigns (backward compat), serves the first asset.
func (h *Handler) DownloadFile(w http.ResponseWriter, r *http.Request) {
	tokenStr := chi.URLParam(r, "token")
	if _, err := uuid.Parse(tokenStr); err != nil {
		http.NotFound(w, r)
		return
	}

	token, err := db.GetToken(h.DB, tokenStr)
	if err != nil || token == nil || token.State != "ACTIVE" {
		http.NotFound(w, r)
		return
	}

	if token.ExpiresAt != nil && token.ExpiresAt.Before(time.Now()) {
		db.ExpireToken(h.DB, token.ID)
		http.Error(w, "Link expired", http.StatusGone)
		return
	}

	campaign, _ := db.GetCampaign(h.DB, token.CampaignID)

	// Enforce access controls on file downloads too
	if result := h.checkAccessControls(r, token, campaign); result != nil {
		http.Error(w, result.Message, http.StatusForbidden)
		return
	}

	// For multi-asset campaigns, check if we have per-asset files
	assets, _ := db.ListCampaignAssets(h.DB, token.CampaignID)
	if len(assets) > 1 {
		// Multi-asset: serve first asset via the per-asset handler
		h.serveAssetFile(w, r, token, campaign, assets[0])
		return
	}

	// Single-asset: serve via legacy path
	if token.WatermarkedPath == nil {
		http.Error(w, "File not ready", http.StatusServiceUnavailable)
		return
	}

	h.recordDownload(r, token, campaign)

	filePath := filepath.Join(h.Cfg.DataDir, *token.WatermarkedPath)
	ext := filepath.Ext(filePath)
	filename := sanitizeFilename(campaign.Name) + ext

	w.Header().Set("Content-Disposition",
		fmt.Sprintf(`attachment; filename="%s"`, filename))
	http.ServeFile(w, r, filePath)
}

// DownloadAssetFile serves a specific asset file for a multi-asset campaign.
// Route: /d/{token}/{assetIdx}/file
func (h *Handler) DownloadAssetFile(w http.ResponseWriter, r *http.Request) {
	tokenStr := chi.URLParam(r, "token")
	idxStr := chi.URLParam(r, "assetIdx")

	if _, err := uuid.Parse(tokenStr); err != nil {
		http.NotFound(w, r)
		return
	}

	token, err := db.GetToken(h.DB, tokenStr)
	if err != nil || token == nil || token.State != "ACTIVE" {
		http.NotFound(w, r)
		return
	}

	if token.ExpiresAt != nil && token.ExpiresAt.Before(time.Now()) {
		db.ExpireToken(h.DB, token.ID)
		http.Error(w, "Link expired", http.StatusGone)
		return
	}

	assetIdx, err := strconv.Atoi(idxStr)
	if err != nil || assetIdx < 0 {
		http.NotFound(w, r)
		return
	}

	campaign, _ := db.GetCampaign(h.DB, token.CampaignID)

	if result := h.checkAccessControls(r, token, campaign); result != nil {
		http.Error(w, result.Message, http.StatusForbidden)
		return
	}
	assets, _ := db.ListCampaignAssets(h.DB, token.CampaignID)

	// Fallback for legacy single-asset campaigns
	if len(assets) == 0 {
		a, _ := db.GetAsset(h.DB, campaign.AssetID)
		if a != nil {
			assets = []model.Asset{*a}
		}
	}

	if assetIdx >= len(assets) {
		http.NotFound(w, r)
		return
	}

	h.serveAssetFile(w, r, token, campaign, assets[assetIdx])
}

// DownloadZip streams all campaign assets for a token as a ZIP archive.
// Route: /d/{token}/zip
func (h *Handler) DownloadZip(w http.ResponseWriter, r *http.Request) {
	tokenStr := chi.URLParam(r, "token")
	if _, err := uuid.Parse(tokenStr); err != nil {
		http.NotFound(w, r)
		return
	}

	token, err := db.GetToken(h.DB, tokenStr)
	if err != nil || token == nil || token.State != "ACTIVE" {
		http.NotFound(w, r)
		return
	}

	if token.ExpiresAt != nil && token.ExpiresAt.Before(time.Now()) {
		db.ExpireToken(h.DB, token.ID)
		http.Error(w, "Link expired", http.StatusGone)
		return
	}

	campaign, _ := db.GetCampaign(h.DB, token.CampaignID)

	if result := h.checkAccessControls(r, token, campaign); result != nil {
		http.Error(w, result.Message, http.StatusForbidden)
		return
	}

	assets, _ := db.ListCampaignAssets(h.DB, token.CampaignID)

	if len(assets) == 0 {
		a, _ := db.GetAsset(h.DB, campaign.AssetID)
		if a != nil {
			assets = []model.Asset{*a}
		}
	}

	if len(assets) == 0 {
		http.Error(w, "No assets", http.StatusInternalServerError)
		return
	}

	h.recordDownload(r, token, campaign)

	zipName := sanitizeFilename(campaign.Name) + ".zip"
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition",
		fmt.Sprintf(`attachment; filename="%s"`, zipName))

	zw := zip.NewWriter(w)
	defer zw.Close()

	for _, asset := range assets {
		wmPath := h.watermarkedAssetPath(token, campaign, asset)
		f, err := os.Open(wmPath)
		if err != nil {
			slog.Error("zip: open watermarked file", "error", err, "path", wmPath)
			continue
		}

		ext := filepath.Ext(asset.OriginalPath)
		if asset.AssetType == "video" {
			ext = ".mp4"
		}
		entryName := sanitizeFilename(asset.OriginalName) + ext

		entry, err := zw.Create(entryName)
		if err != nil {
			f.Close()
			slog.Error("zip: create entry", "error", err)
			continue
		}
		io.Copy(entry, f)
		f.Close()
	}
}

// serveAssetFile serves a single watermarked asset file for a token.
func (h *Handler) serveAssetFile(w http.ResponseWriter, r *http.Request, token *model.DownloadToken, campaign *model.Campaign, asset model.Asset) {
	wmPath := h.watermarkedAssetPath(token, campaign, asset)

	if _, err := os.Stat(wmPath); err != nil {
		http.Error(w, "File not ready", http.StatusServiceUnavailable)
		return
	}

	h.recordDownloadForAsset(r, token, campaign, asset.ID)

	ext := filepath.Ext(asset.OriginalPath)
	if asset.AssetType == "video" {
		ext = ".mp4"
	}
	filename := sanitizeFilename(asset.OriginalName) + ext

	w.Header().Set("Content-Disposition",
		fmt.Sprintf(`attachment; filename="%s"`, filename))
	http.ServeFile(w, r, wmPath)
}

// watermarkedAssetPath returns the disk path for a watermarked asset file.
func (h *Handler) watermarkedAssetPath(token *model.DownloadToken, campaign *model.Campaign, asset model.Asset) string {
	ext := filepath.Ext(asset.OriginalPath)
	if asset.AssetType == "video" {
		ext = ".mp4"
	}

	// Multi-asset path: data/watermarked/{campaign_id}/{token_id}/{asset_id}.ext
	multiPath := filepath.Join(h.Cfg.DataDir, "watermarked", campaign.ID, token.ID, asset.ID+ext)
	if _, err := os.Stat(multiPath); err == nil {
		return multiPath
	}

	// Legacy single-asset path: data/watermarked/{campaign_id}/{token_id}.ext
	if token.WatermarkedPath != nil {
		return filepath.Join(h.Cfg.DataDir, *token.WatermarkedPath)
	}

	return multiPath // will 404 naturally
}

// recordDownload increments download count and records event/webhook/email.
func (h *Handler) recordDownload(r *http.Request, token *model.DownloadToken, campaign *model.Campaign) {
	h.recordDownloadForAsset(r, token, campaign, campaign.AssetID)
}

// recordDownloadForAsset records a download event for a specific asset.
func (h *Handler) recordDownloadForAsset(r *http.Request, token *model.DownloadToken, campaign *model.Campaign, assetID string) {
	_, _, err := db.IncrementDownloadCount(h.DB, token.ID)
	if err != nil {
		slog.Error("increment download count", "error", err)
	}

	event := &model.DownloadEvent{
		ID:          uuid.New().String(),
		TokenID:     token.ID,
		CampaignID:  token.CampaignID,
		RecipientID: token.RecipientID,
		AssetID:     assetID,
		IPAddress:   realIP(r),
		UserAgent:   r.UserAgent(),
	}
	db.InsertDownloadEvent(h.DB, event)

	// Dispatch download webhook
	recipient, _ := db.GetRecipient(h.DB, token.RecipientID)
	if h.Webhook != nil {
		webhookData := map[string]interface{}{
			"token_id":      token.ID,
			"campaign_id":   token.CampaignID,
			"campaign_name": campaign.Name,
			"recipient_id":  token.RecipientID,
			"asset_id":      assetID,
			"ip_address":    event.IPAddress,
		}
		if recipient != nil {
			webhookData["recipient_name"] = recipient.Name
			webhookData["recipient_email"] = recipient.Email
		}
		h.Webhook.Dispatch(campaign.AccountID, "download", webhookData)
	}

	// Send download notification email to campaign owner if enabled
	if h.Mailer != nil && h.Mailer.Enabled() {
		owner, _ := db.GetAccountByID(h.DB, campaign.AccountID)
		if owner != nil && owner.NotifyOnDownload {
			recipientName := ""
			recipientEmail := ""
			if recipient != nil {
				recipientName = recipient.Name
				recipientEmail = recipient.Email
			}
			downloadTime := time.Now().UTC().Format("2006-01-02 15:04 UTC")
			ipAddress := event.IPAddress
			go func() {
				if err := h.Mailer.SendDownloadNotification(owner.Email, owner.Name, campaign.Name, recipientName, recipientEmail, downloadTime, ipAddress); err != nil {
					slog.Error("send download notification", "error", err)
				}
			}()
		}
	}
}

func realIP(r *http.Request) string {
	if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
		parts := strings.Split(xff, ",")
		return strings.TrimSpace(parts[0])
	}
	if xri := r.Header.Get("X-Real-IP"); xri != "" {
		return xri
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

func sanitizeFilename(name string) string {
	replacer := strings.NewReplacer(
		"/", "_",
		"\\", "_",
		":", "_",
		"*", "_",
		"?", "_",
		"\"", "_",
		"<", "_",
		">", "_",
		"|", "_",
	)
	s := replacer.Replace(name)
	if len(s) > 200 {
		s = s[:200]
	}
	return s
}
