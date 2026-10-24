package handler

import (
	"archive/zip"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/YannKr/downloadonce/internal/db"
	"github.com/YannKr/downloadonce/internal/model"
	"github.com/YannKr/downloadonce/internal/watermark"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
)

type downloadPageData struct {
	Campaign  *model.Campaign
	Asset     *model.Asset  // primary/single asset (backward compat)
	Assets    []model.Asset // all campaign assets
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
	if campaign == nil {
		h.render(w, r, "download_expired.html", PageData{Title: "Not Found"})
		return
	}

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
	if campaign == nil {
		slog.Error("download: token has no campaign", "token", token.ID, "campaign", token.CampaignID)
		http.NotFound(w, r)
		return
	}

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

	// Open the file before the download is counted. A missing or unreadable
	// file used to burn the recipient's only download and then 404.
	filePath := filepath.Join(h.Cfg.DataDir, *token.WatermarkedPath)
	f, fi, err := openServable(filePath)
	if err != nil {
		slog.Error("download: open file", "error", err, "token", token.ID)
		http.Error(w, "File not ready", http.StatusServiceUnavailable)
		return
	}
	defer f.Close()

	if !h.recordDownload(w, r, token, campaign) {
		return
	}

	ext := filepath.Ext(filePath)
	filename := sanitizeFilename(campaign.Name) + ext

	w.Header().Set("Content-Disposition",
		fmt.Sprintf(`attachment; filename="%s"`, filename))
	http.ServeContent(w, r, filename, fi.ModTime(), f)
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
	if campaign == nil {
		slog.Error("download: token has no campaign", "token", token.ID, "campaign", token.CampaignID)
		http.NotFound(w, r)
		return
	}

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
	if campaign == nil {
		slog.Error("download: token has no campaign", "token", token.ID, "campaign", token.CampaignID)
		http.NotFound(w, r)
		return
	}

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

	// Open every file before the download is counted, as DownloadFile does,
	// so a missing one cannot spend the link on an incomplete archive.
	files := make([]*os.File, 0, len(assets))
	defer func() {
		for _, f := range files {
			f.Close()
		}
	}()
	for _, asset := range assets {
		wmPath := h.watermarkedAssetPath(token, campaign, asset)
		f, _, err := openServable(wmPath)
		if err != nil {
			slog.Error("zip: open watermarked file", "error", err, "path", wmPath)
			http.Error(w, "File not ready", http.StatusServiceUnavailable)
			return
		}
		files = append(files, f)
	}

	if !h.recordDownload(w, r, token, campaign) {
		return
	}

	zipName := sanitizeFilename(campaign.Name) + ".zip"
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition",
		fmt.Sprintf(`attachment; filename="%s"`, zipName))

	zw := zip.NewWriter(w)
	defer zw.Close()

	for i, asset := range assets {
		ext := filepath.Ext(asset.OriginalPath)
		if asset.AssetType == "video" {
			ext = ".mp4"
		}
		entryName := sanitizeFilename(asset.OriginalName) + ext

		entry, err := zw.Create(entryName)
		if err != nil {
			slog.Error("zip: create entry", "error", err)
			continue
		}
		io.Copy(entry, files[i])
	}
}

// serveAssetFile serves a single watermarked asset file for a token.
func (h *Handler) serveAssetFile(w http.ResponseWriter, r *http.Request, token *model.DownloadToken, campaign *model.Campaign, asset model.Asset) {
	wmPath := h.watermarkedAssetPath(token, campaign, asset)

	// Open the file before the download is counted, as DownloadFile does.
	f, fi, err := openServable(wmPath)
	if err != nil {
		slog.Error("download: open file", "error", err, "token", token.ID, "asset", asset.ID)
		http.Error(w, "File not ready", http.StatusServiceUnavailable)
		return
	}
	defer f.Close()

	if !h.recordDownloadForAsset(w, r, token, campaign, asset.ID) {
		return
	}

	ext := filepath.Ext(asset.OriginalPath)
	if asset.AssetType == "video" {
		ext = ".mp4"
	}
	filename := sanitizeFilename(asset.OriginalName) + ext

	w.Header().Set("Content-Disposition",
		fmt.Sprintf(`attachment; filename="%s"`, filename))
	http.ServeContent(w, r, filename, fi.ModTime(), f)
}

// openServable opens a watermarked file and checks that it is a regular
// file that can be served. The caller closes it.
func openServable(path string) (*os.File, os.FileInfo, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, nil, err
	}
	fi, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, nil, err
	}
	if fi.IsDir() {
		f.Close()
		return nil, nil, fmt.Errorf("%s is a directory", path)
	}
	return f, fi, nil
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

// recordDownload counts the download and records event/webhook/email. It
// reports false, having already answered the request, when the download
// must not go ahead.
func (h *Handler) recordDownload(w http.ResponseWriter, r *http.Request, token *model.DownloadToken, campaign *model.Campaign) bool {
	return h.recordDownloadForAsset(w, r, token, campaign, campaign.AssetID)
}

// recordDownloadForAsset counts a download of a specific asset and records
// its event. It reports false, having already answered the request, when the
// download must not go ahead.
func (h *Handler) recordDownloadForAsset(w http.ResponseWriter, r *http.Request, token *model.DownloadToken, campaign *model.Campaign, assetID string) bool {
	// The UPDATE is the authority on whether this request may have the file.
	// It only matches a token that is still ACTIVE, so of two parallel
	// requests for a single-use link exactly one wins and the other is told
	// the link is used. Nothing is served unless a row changed.
	_, _, err := db.IncrementDownloadCount(h.DB, token.ID)
	if errors.Is(err, sql.ErrNoRows) {
		http.Error(w, "Link already used", http.StatusGone)
		return false
	}
	if err != nil {
		slog.Error("download: increment count", "error", err, "token", token.ID)
		http.Error(w, "Internal error", 500)
		return false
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
	return true
}

// realIP returns the client IP recorded in the audit trail. Handler.RealIP has
// already resolved r.RemoteAddr from X-Forwarded-For where the connection came
// from a trusted proxy, so the headers must not be read again here.
func realIP(r *http.Request) string {
	return hostOnly(r.RemoteAddr)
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
