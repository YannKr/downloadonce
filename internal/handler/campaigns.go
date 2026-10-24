package handler

import (
	"encoding/csv"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/YannKr/downloadonce/internal/auth"
	"github.com/YannKr/downloadonce/internal/db"
	"github.com/YannKr/downloadonce/internal/model"
	"github.com/YannKr/downloadonce/internal/watermark"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
)

type campaignNewData struct {
	Assets           []model.Asset
	Recipients       []model.Recipient
	Groups           []model.RecipientGroupSummary
	Name             string
	AssetID          string   // backward compat for single-asset
	SelectedAssetIDs []string // multi-asset selection
	MaxDownloads     string
	ExpiresAt        string
	SelectedIDs      map[string]bool
	SelectedGroups   map[string]bool
	VisibleWM        bool
	InvisibleWM      bool
	// Access controls
	DownloadPassword   string
	IPAllowlist        string
	AccessStart        string
	AccessEnd          string
	RequireEmailVerify bool
	// Branding
	CampaignMessage string
}

type campaignDetailData struct {
	Campaign            model.CampaignSummary
	Asset               model.Asset   // primary asset (first in list, backward compat)
	Assets              []model.Asset // all campaign assets
	Tokens              []model.TokenWithRecipient
	Jobs                map[string]model.Job // keyed by token_id
	BaseURL             string
	AvailableRecipients []model.Recipient
	AssetAnalytics      []db.AssetAnalytics // per-asset download breakdown
	StorageEstimate     string              // human-readable storage estimate
}

func (h *Handler) CampaignList(w http.ResponseWriter, r *http.Request) {
	accountID := auth.AccountFromContext(r.Context())
	showArchived := r.URL.Query().Get("archived") == "1"
	campaigns, err := db.ListCampaigns(h.DB, accountID, false, showArchived)
	if err != nil {
		slog.Error("list campaigns", "error", err)
		http.Error(w, "Internal error", 500)
		return
	}
	h.renderAuth(w, r, "campaign_list.html", "My Campaigns", map[string]interface{}{
		"Campaigns":    campaigns,
		"ShowArchived": showArchived,
	})
}

func (h *Handler) CampaignNewForm(w http.ResponseWriter, r *http.Request) {
	accountID := auth.AccountFromContext(r.Context())
	assets, _ := db.ListAssets(h.DB, accountID, false)
	recipients, _ := db.ListRecipients(h.DB, accountID, false)
	groups, _ := db.ListRecipientGroups(h.DB, accountID)
	h.renderAuth(w, r, "campaign_new.html", "New Campaign", campaignNewData{
		Assets:         assets,
		Recipients:     recipients,
		Groups:         groups,
		SelectedIDs:    make(map[string]bool),
		SelectedGroups: make(map[string]bool),
		VisibleWM:      true,
		InvisibleWM:    true,
	})
}

func (h *Handler) CampaignCreate(w http.ResponseWriter, r *http.Request) {
	accountID := auth.AccountFromContext(r.Context())
	r.ParseForm()

	// Support both multi-asset (asset_ids[]) and single-asset (asset_id) form fields
	assetIDs := r.Form["asset_ids"]
	if len(assetIDs) == 0 {
		if single := r.FormValue("asset_id"); single != "" {
			assetIDs = []string{single}
		}
	}

	name := strings.TrimSpace(r.FormValue("name"))
	recipientIDs := h.ownedRecipientIDs(r.Form["recipient_ids"], accountID)
	groupIDs := r.Form["group_ids"]

	// Expand groups and deduplicate with directly selected recipients
	seen := make(map[string]struct{})
	finalIDs := make([]string, 0)
	for _, rid := range recipientIDs {
		if _, ok := seen[rid]; !ok {
			seen[rid] = struct{}{}
			finalIDs = append(finalIDs, rid)
		}
	}
	for _, gid := range groupIDs {
		members, _ := db.ListGroupMemberIDs(h.DB, gid, accountID)
		for _, rid := range members {
			if _, ok := seen[rid]; !ok {
				seen[rid] = struct{}{}
				finalIDs = append(finalIDs, rid)
			}
		}
	}

	if len(assetIDs) == 0 || name == "" || len(finalIDs) == 0 {
		assets, _ := db.ListAssets(h.DB, accountID, false)
		recipients, _ := db.ListRecipients(h.DB, accountID, false)
		groups, _ := db.ListRecipientGroups(h.DB, accountID)
		selected := make(map[string]bool)
		for _, rid := range recipientIDs {
			selected[rid] = true
		}
		selectedGroups := make(map[string]bool)
		for _, gid := range groupIDs {
			selectedGroups[gid] = true
		}
		h.render(w, r, "campaign_new.html", PageData{
			Title: "New Campaign", Authenticated: true,
			IsAdmin: auth.IsAdmin(r.Context()), UserName: auth.NameFromContext(r.Context()),
			Error: "At least one asset, a name, and at least one recipient or group are required.",
			Data: campaignNewData{
				Assets:             assets,
				Recipients:         recipients,
				Groups:             groups,
				Name:               name,
				SelectedAssetIDs:   assetIDs,
				MaxDownloads:       r.FormValue("max_downloads"),
				ExpiresAt:          r.FormValue("expires_at"),
				SelectedIDs:        selected,
				SelectedGroups:     selectedGroups,
				VisibleWM:          r.FormValue("visible_wm") == "on",
				InvisibleWM:        r.FormValue("invisible_wm") == "on",
				DownloadPassword:   r.FormValue("download_password"),
				IPAllowlist:        r.FormValue("ip_allowlist"),
				AccessStart:        r.FormValue("access_start"),
				AccessEnd:          r.FormValue("access_end"),
				RequireEmailVerify: r.FormValue("require_email_verify") == "on",
				CampaignMessage:    r.FormValue("campaign_message"),
			},
		})
		return
	}

	// Validate all assets exist and belong to the caller. An asset id from
	// the form is not enough on its own: another account's asset is treated
	// exactly like one that does not exist.
	var validAssets []model.Asset
	for _, aid := range assetIDs {
		asset, err := db.GetAsset(h.DB, aid)
		if err != nil || asset == nil || asset.AccountID != accountID {
			slog.Warn("campaign create: invalid asset_id", "asset_id", aid)
			continue
		}
		validAssets = append(validAssets, *asset)
	}
	if len(validAssets) == 0 {
		http.Error(w, "No valid assets selected", 400)
		return
	}

	// Use first asset as the legacy asset_id on campaigns table
	campaign := &model.Campaign{
		ID:                 uuid.New().String(),
		AccountID:          accountID,
		AssetID:            validAssets[0].ID,
		Name:               name,
		VisibleWM:          r.FormValue("visible_wm") == "on",
		InvisibleWM:        r.FormValue("invisible_wm") == "on",
		RequireEmailVerify: r.FormValue("require_email_verify") == "on",
		State:              "DRAFT",
	}

	// Default to a single download per recipient. Leaving this unset used to
	// mean unlimited, which is the opposite of what the product promises.
	maxDownloads := 1
	if n, err := strconv.Atoi(r.FormValue("max_downloads")); err == nil && n > 0 {
		maxDownloads = n
	}
	campaign.MaxDownloads = &maxDownloads

	if expiry := r.FormValue("expires_at"); expiry != "" {
		if t, err := time.Parse("2006-01-02T15:04", expiry); err == nil {
			campaign.ExpiresAt = &t
		}
	}

	// Access controls
	if pw := strings.TrimSpace(r.FormValue("download_password")); pw != "" {
		hash, err := HashDownloadPassword(pw)
		if err != nil {
			slog.Error("hash download password", "error", err)
		} else {
			campaign.DownloadPasswordHash = hash
		}
	}
	if ipRaw := strings.TrimSpace(r.FormValue("ip_allowlist")); ipRaw != "" {
		cidrJSON, err := ParseCIDRList(ipRaw)
		if err != nil {
			slog.Warn("invalid CIDR input", "error", err)
		} else {
			campaign.IPAllowlist = cidrJSON
		}
	}
	if start := r.FormValue("access_start"); start != "" {
		if t, err := time.Parse("2006-01-02T15:04", start); err == nil {
			campaign.AccessStart = &t
		}
	}
	if end := r.FormValue("access_end"); end != "" {
		if t, err := time.Parse("2006-01-02T15:04", end); err == nil {
			campaign.AccessEnd = &t
		}
	}
	campaign.CampaignMessage = strings.TrimSpace(r.FormValue("campaign_message"))

	if err := db.CreateCampaign(h.DB, campaign); err != nil {
		slog.Error("create campaign", "error", err)
		http.Error(w, "Internal error", 500)
		return
	}

	// Link assets to campaign via campaign_assets
	for i, asset := range validAssets {
		ca := &model.CampaignAsset{
			ID:         uuid.New().String(),
			CampaignID: campaign.ID,
			AssetID:    asset.ID,
			SortOrder:  i,
		}
		if err := db.AddCampaignAsset(h.DB, ca); err != nil {
			slog.Error("add campaign asset", "error", err, "asset_id", asset.ID)
		}
	}

	for _, rid := range finalIDs {
		token := &model.DownloadToken{
			ID:           uuid.New().String(),
			CampaignID:   campaign.ID,
			RecipientID:  rid,
			MaxDownloads: campaign.MaxDownloads,
			State:        "PENDING",
			ExpiresAt:    campaign.ExpiresAt,
		}
		if err := db.CreateToken(h.DB, token); err != nil {
			slog.Error("create token", "error", err)
			continue
		}
	}

	db.InsertAuditLog(h.DB, accountID, "campaign_created", "campaign", campaign.ID, campaign.Name, r.RemoteAddr)
	http.Redirect(w, r, "/campaigns/"+campaign.ID, http.StatusSeeOther)
}

func (h *Handler) CampaignDetail(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	accountID := auth.AccountFromContext(r.Context())
	isAdmin := auth.IsAdmin(r.Context())

	campaign, err := db.GetCampaign(h.DB, id)
	if err != nil || campaign == nil {
		http.NotFound(w, r)
		return
	}
	if campaign.AccountID != accountID && !isAdmin {
		http.NotFound(w, r)
		return
	}

	// Get campaign summary for display (use showAll for admin, filtered for member)
	campaigns, _ := db.ListCampaigns(h.DB, accountID, isAdmin, false)
	var cs *model.CampaignSummary
	for i := range campaigns {
		if campaigns[i].ID == id {
			cs = &campaigns[i]
			break
		}
	}
	if cs == nil {
		http.NotFound(w, r)
		return
	}

	// Load campaign assets (multi-asset)
	campaignAssets, _ := db.ListCampaignAssets(h.DB, id)

	// Fallback to legacy asset_id if no campaign_assets exist
	var primaryAsset *model.Asset
	if len(campaignAssets) > 0 {
		primaryAsset = &campaignAssets[0]
	} else {
		primaryAsset, _ = db.GetAsset(h.DB, cs.AssetID)
	}
	if primaryAsset == nil {
		http.NotFound(w, r)
		return
	}

	tokens, _ := db.ListTokensByCampaign(h.DB, id)

	// Load download events for each token
	for i := range tokens {
		events, _ := db.ListDownloadEventsByToken(h.DB, tokens[i].ID)
		tokens[i].DownloadEvents = events
	}

	// Load jobs for progress display (PENDING/RUNNING) and error display (FAILED)
	jobMap := make(map[string]model.Job)
	{
		jobs, _ := db.ListJobsByCampaign(h.DB, id)
		for _, j := range jobs {
			if j.State == "PENDING" || j.State == "RUNNING" || j.State == "FAILED" {
				jobMap[j.TokenID] = j
			}
		}
	}

	// Build set of already-added recipient IDs for filtering
	added := make(map[string]struct{}, len(tokens))
	for _, t := range tokens {
		added[t.RecipientID] = struct{}{}
	}
	allRecipients, _ := db.ListRecipients(h.DB, accountID, false)
	var available []model.Recipient
	for _, rec := range allRecipients {
		if _, ok := added[rec.ID]; !ok {
			available = append(available, rec)
		}
	}

	// Per-asset analytics (for multi-asset campaigns)
	assetAnalytics, _ := db.AssetAnalyticsByCampaign(h.DB, id)

	// Storage estimate: sum of asset sizes * recipient count * compression factor
	var totalAssetBytes int64
	for _, a := range campaignAssets {
		totalAssetBytes += a.FileSize
	}
	if totalAssetBytes == 0 && primaryAsset != nil {
		totalAssetBytes = primaryAsset.FileSize
	}
	estimatedBytes := int64(float64(totalAssetBytes) * float64(len(tokens)) * h.Cfg.WMCompressionFactor)
	storageEstimate := formatStorageEstimate(estimatedBytes)

	h.renderAuth(w, r, "campaign_detail.html", cs.Name, campaignDetailData{
		Campaign:            *cs,
		Asset:               *primaryAsset,
		Assets:              campaignAssets,
		Tokens:              tokens,
		Jobs:                jobMap,
		BaseURL:             h.Cfg.BaseURL,
		AvailableRecipients: available,
		AssetAnalytics:      assetAnalytics,
		StorageEstimate:     storageEstimate,
	})
}

func (h *Handler) CampaignPublish(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	accountID := auth.AccountFromContext(r.Context())

	campaign, err := db.GetCampaign(h.DB, id)
	if err != nil || campaign == nil || (campaign.AccountID != accountID && !auth.IsAdmin(r.Context())) {
		http.NotFound(w, r)
		return
	}

	if campaign.State != "DRAFT" {
		http.Redirect(w, r, "/campaigns/"+id, http.StatusSeeOther)
		return
	}

	tokens, _ := db.ListTokensByCampaign(h.DB, id)
	if len(tokens) == 0 {
		http.Error(w, "No recipients", 400)
		return
	}

	// Load campaign assets (multi-asset)
	assets, _ := db.ListCampaignAssets(h.DB, id)
	if len(assets) == 0 {
		// Fallback to legacy single asset_id
		asset, err := db.GetAsset(h.DB, campaign.AssetID)
		if err != nil || asset == nil {
			http.Error(w, "Asset not found", 500)
			return
		}
		assets = []model.Asset{*asset}
	}

	// Set campaign to PROCESSING and enqueue one watermark job per (token, asset) combination
	db.SetCampaignPublished(h.DB, id)
	for _, t := range tokens {
		for _, asset := range assets {
			jobType := watermark.JobTypeForAsset(asset.AssetType)
			job := &model.Job{
				ID:         uuid.New().String(),
				JobType:    jobType,
				CampaignID: id,
				TokenID:    t.ID,
				AssetID:    asset.ID,
			}
			if err := db.EnqueueJob(h.DB, job); err != nil {
				slog.Error("enqueue watermark job", "error", err, "token", t.ID, "asset", asset.ID)
			}
		}
	}
	db.InsertAuditLog(h.DB, accountID, "campaign_published", "campaign", id, campaign.Name, r.RemoteAddr)

	// Send download link emails if SMTP is configured
	if h.Mailer != nil && h.Mailer.Enabled() {
		for _, t := range tokens {
			downloadURL := h.Cfg.BaseURL + "/d/" + t.ID
			go func(toEmail, name, url string) {
				if err := h.Mailer.SendDownloadLink(toEmail, name, campaign.Name, url); err != nil {
					slog.Error("send download email", "error", err, "to", toEmail)
				}
			}(t.RecipientEmail, t.RecipientName, downloadURL)
		}
	}

	setFlash(w, "Campaign published. Watermarking in progress.")
	http.Redirect(w, r, "/campaigns/"+id, http.StatusSeeOther)
}

func (h *Handler) TokenRevoke(w http.ResponseWriter, r *http.Request) {
	campaignID := chi.URLParam(r, "id")
	tokenID := chi.URLParam(r, "tokenID")
	accountID := auth.AccountFromContext(r.Context())

	campaign, err := db.GetCampaign(h.DB, campaignID)
	if err != nil || campaign == nil || (campaign.AccountID != accountID && !auth.IsAdmin(r.Context())) {
		http.NotFound(w, r)
		return
	}

	revoked, err := db.ExpireTokenInCampaign(h.DB, tokenID, campaignID)
	if err != nil {
		slog.Error("revoke token", "error", err)
		http.Error(w, "Internal error", 500)
		return
	}
	if !revoked {
		http.NotFound(w, r)
		return
	}

	db.InsertAuditLog(h.DB, accountID, "token_revoked", "token", tokenID, "", r.RemoteAddr)
	setFlash(w, "Token revoked.")
	http.Redirect(w, r, "/campaigns/"+campaignID, http.StatusSeeOther)
}

func (h *Handler) CampaignClone(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	accountID := auth.AccountFromContext(r.Context())

	src, err := db.GetCampaign(h.DB, id)
	if err != nil || src == nil || (src.AccountID != accountID && !auth.IsAdmin(r.Context())) {
		http.NotFound(w, r)
		return
	}

	srcTokens, err := db.ListTokensByCampaign(h.DB, id)
	if err != nil {
		slog.Error("clone: list tokens", "error", err)
		http.Error(w, "Internal error", 500)
		return
	}
	recipientIDs := make([]string, 0, len(srcTokens))
	for _, t := range srcTokens {
		recipientIDs = append(recipientIDs, t.RecipientID)
	}

	r.ParseForm()

	name := strings.TrimSpace(r.FormValue("name"))
	if name == "" {
		name = src.Name + " (copy)"
	}

	assetID := r.FormValue("asset_id")
	if assetID == "" {
		assetID = src.AssetID
	}

	// The asset id may come from the form, so existence is not enough: the
	// clone's account has to own it. CampaignCreate makes the same check.
	assetMissing := false
	if a, _ := db.GetAsset(h.DB, assetID); a == nil || a.AccountID != accountID {
		assetMissing = true
		assetID = ""
	}

	newExpiry := src.ExpiresAt
	if raw := r.FormValue("expires_at"); raw != "" {
		if t, terr := time.Parse("2006-01-02T15:04", raw); terr == nil {
			newExpiry = &t
		}
	}

	newCampaign := &model.Campaign{
		ID:                   uuid.New().String(),
		AccountID:            accountID,
		AssetID:              assetID,
		Name:                 name,
		MaxDownloads:         src.MaxDownloads,
		ExpiresAt:            newExpiry,
		VisibleWM:            src.VisibleWM,
		InvisibleWM:          src.InvisibleWM,
		State:                "DRAFT",
		DownloadPasswordHash: src.DownloadPasswordHash,
		IPAllowlist:          src.IPAllowlist,
		AccessStart:          src.AccessStart,
		AccessEnd:            src.AccessEnd,
		RequireEmailVerify:   src.RequireEmailVerify,
		CampaignMessage:      src.CampaignMessage,
	}

	skipped, err := db.CloneCampaign(h.DB, newCampaign, recipientIDs, id)
	if err != nil {
		slog.Error("clone campaign", "src", id, "error", err)
		http.Error(w, "Internal error", 500)
		return
	}

	db.InsertAuditLog(h.DB, accountID, "campaign_cloned", "campaign", newCampaign.ID, newCampaign.Name, r.RemoteAddr)

	flashMsg := "Campaign cloned successfully."
	if assetMissing {
		flashMsg = "Campaign cloned, but the original asset no longer exists — please select a new asset before publishing."
	} else if skipped > 0 {
		flashMsg = fmt.Sprintf("Campaign cloned. %d recipient(s) were skipped because they no longer exist.", skipped)
	}
	setFlash(w, flashMsg)
	http.Redirect(w, r, "/campaigns/"+newCampaign.ID, http.StatusSeeOther)
}

func (h *Handler) CampaignExportLinks(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	accountID := auth.AccountFromContext(r.Context())

	campaign, err := db.GetCampaign(h.DB, id)
	if err != nil || campaign == nil || (campaign.AccountID != accountID && !auth.IsAdmin(r.Context())) {
		http.NotFound(w, r)
		return
	}

	switch campaign.State {
	case "PROCESSING", "READY", "EXPIRED", "PARTIAL", "FAILED":
		// allowed
	default:
		http.Error(w, "Export is only available after a campaign has been published.", http.StatusBadRequest)
		return
	}

	tokens, err := db.ListTokensByCampaign(h.DB, id)
	if err != nil {
		slog.Error("export-links: list tokens", "error", err)
		http.Error(w, "Internal error", 500)
		return
	}

	format := r.URL.Query().Get("format")
	safeName := sanitizeFilename(campaign.Name)

	switch format {
	case "csv":
		w.Header().Set("Content-Type", "text/csv; charset=utf-8")
		w.Header().Set("Content-Disposition",
			fmt.Sprintf(`attachment; filename="%s-links.csv"`, safeName))
		wr := csv.NewWriter(w)
		wr.Write([]string{"name", "email", "org", "download_url", "token_state", "download_count"})
		for _, t := range tokens {
			wr.Write([]string{
				t.RecipientName, t.RecipientEmail, t.RecipientOrg,
				h.Cfg.BaseURL + "/d/" + t.ID,
				t.State, strconv.Itoa(t.DownloadCount),
			})
		}
		wr.Flush()
	default:
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Header().Set("Content-Disposition",
			fmt.Sprintf(`attachment; filename="%s-links.txt"`, safeName))
		for _, t := range tokens {
			fmt.Fprintf(w, "%s <%s> → %s\n",
				t.RecipientName, t.RecipientEmail, h.Cfg.BaseURL+"/d/"+t.ID)
		}
	}
}

func (h *Handler) CampaignAddRecipients(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	accountID := auth.AccountFromContext(r.Context())

	campaign, err := db.GetCampaign(h.DB, id)
	if err != nil || campaign == nil || (campaign.AccountID != accountID && !auth.IsAdmin(r.Context())) {
		http.NotFound(w, r)
		return
	}

	switch campaign.State {
	case "DRAFT", "PROCESSING", "READY", "PARTIAL", "FAILED":
		// allowed
	default:
		http.Error(w, "Cannot add recipients to a campaign in state "+campaign.State, http.StatusBadRequest)
		return
	}

	r.ParseForm()
	recipientIDs := h.ownedRecipientIDs(r.Form["recipient_ids"], campaign.AccountID)
	if len(recipientIDs) == 0 {
		setFlash(w, "No recipients selected.")
		http.Redirect(w, r, "/campaigns/"+id, http.StatusSeeOther)
		return
	}

	// Load campaign assets for job creation
	assets, _ := db.ListCampaignAssets(h.DB, id)
	if len(assets) == 0 {
		asset, err := db.GetAsset(h.DB, campaign.AssetID)
		if err != nil || asset == nil {
			http.Error(w, "Asset not found", http.StatusInternalServerError)
			return
		}
		assets = []model.Asset{*asset}
	}

	added := 0
	for _, rid := range recipientIDs {
		token := &model.DownloadToken{
			ID:           uuid.New().String(),
			CampaignID:   campaign.ID,
			RecipientID:  rid,
			MaxDownloads: campaign.MaxDownloads,
			State:        "PENDING",
			ExpiresAt:    campaign.ExpiresAt,
		}
		if err := db.CreateToken(h.DB, token); err != nil {
			slog.Error("add recipient token", "error", err, "recipient_id", rid)
			continue
		}
		// For published campaigns, immediately enqueue watermark jobs for all assets
		if campaign.State != "DRAFT" {
			for _, asset := range assets {
				jobType := watermark.JobTypeForAsset(asset.AssetType)
				job := &model.Job{
					ID:         uuid.New().String(),
					JobType:    jobType,
					CampaignID: campaign.ID,
					TokenID:    token.ID,
					AssetID:    asset.ID,
				}
				if err := db.EnqueueJob(h.DB, job); err != nil {
					slog.Error("enqueue watermark job for new token", "error", err, "token", token.ID, "asset", asset.ID)
				}
			}
		}
		added++
	}

	// Put campaign back to PROCESSING so the worker picks up the new jobs
	if added > 0 && (campaign.State == "READY" || campaign.State == "PARTIAL" || campaign.State == "FAILED") {
		db.UpdateCampaignState(h.DB, id, "PROCESSING")
	}

	db.InsertAuditLog(h.DB, accountID, "recipients_added", "campaign", id, campaign.Name, r.RemoteAddr)
	setFlash(w, fmt.Sprintf("%d recipient(s) added.", added))
	http.Redirect(w, r, "/campaigns/"+id, http.StatusSeeOther)
}

func (h *Handler) TokenRetry(w http.ResponseWriter, r *http.Request) {
	campaignID := chi.URLParam(r, "id")
	tokenID := chi.URLParam(r, "tokenID")
	accountID := auth.AccountFromContext(r.Context())

	campaign, err := db.GetCampaign(h.DB, campaignID)
	if err != nil || campaign == nil || (campaign.AccountID != accountID && !auth.IsAdmin(r.Context())) {
		http.NotFound(w, r)
		return
	}

	job, err := db.GetJobByTokenInCampaign(h.DB, tokenID, campaignID)
	if err != nil || job == nil {
		setFlash(w, "Job not found.")
		http.Redirect(w, r, "/campaigns/"+campaignID, http.StatusSeeOther)
		return
	}
	if job.State != "FAILED" {
		setFlash(w, "Token is not in a failed state.")
		http.Redirect(w, r, "/campaigns/"+campaignID, http.StatusSeeOther)
		return
	}

	if err := db.ResetJobForManualRetry(h.DB, job.ID); err != nil {
		slog.Error("manual retry", "error", err)
		setFlash(w, "Retry failed.")
		http.Redirect(w, r, "/campaigns/"+campaignID, http.StatusSeeOther)
		return
	}

	// If campaign is in FAILED or PARTIAL state, move back to PROCESSING
	if campaign.State == "FAILED" || campaign.State == "PARTIAL" {
		db.UpdateCampaignState(h.DB, campaignID, "PROCESSING")
	}

	db.InsertAuditLog(h.DB, accountID, "token_retry", "token", tokenID, "", r.RemoteAddr)
	setFlash(w, "Retry queued.")
	http.Redirect(w, r, "/campaigns/"+campaignID, http.StatusSeeOther)
}

func (h *Handler) CampaignArchive(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	accountID := auth.AccountFromContext(r.Context())

	campaign, err := db.GetCampaign(h.DB, id)
	if err != nil || campaign == nil || (campaign.AccountID != accountID && !auth.IsAdmin(r.Context())) {
		http.NotFound(w, r)
		return
	}
	if campaign.State == "ARCHIVED" {
		http.Redirect(w, r, "/campaigns", http.StatusSeeOther)
		return
	}

	if err := db.ArchiveCampaign(h.DB, id); err != nil {
		slog.Error("archive campaign", "error", err)
		http.Error(w, "Internal error", 500)
		return
	}
	db.InsertAuditLog(h.DB, accountID, "campaign_archived", "campaign", id, campaign.Name, r.RemoteAddr)
	setFlash(w, "Campaign archived.")
	http.Redirect(w, r, "/campaigns", http.StatusSeeOther)
}

func formatStorageEstimate(bytes int64) string {
	if bytes <= 0 {
		return ""
	}
	switch {
	case bytes >= 1<<30:
		return fmt.Sprintf("%.1f GB", float64(bytes)/float64(1<<30))
	case bytes >= 1<<20:
		return fmt.Sprintf("%.1f MB", float64(bytes)/float64(1<<20))
	case bytes >= 1<<10:
		return fmt.Sprintf("%.1f KB", float64(bytes)/float64(1<<10))
	default:
		return fmt.Sprintf("%d B", bytes)
	}
}
