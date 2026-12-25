package handler

import (
	"archive/zip"
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/YannKr/downloadonce/internal/db"
	"github.com/YannKr/downloadonce/internal/model"
)

// seedMultiAssetToken builds a single-use ACTIVE token on a campaign with two
// video assets and writes the watermarked file of each asset whose index is
// in written. It returns the token and campaign ids and the two assets.
func seedMultiAssetToken(t *testing.T, h *Handler, written ...int) (tokenID, campaignID string, assets []model.Asset) {
	t.Helper()
	firstID, recipientID := seedAccountAssetRecipient(t, h.DB, "acct-a")
	second := &model.Asset{
		ID: "acct-a-asset-2", AccountID: "acct-a", OriginalName: "clip2.mp4",
		AssetType: "video", OriginalPath: "originals/acct-a-asset-2/source.mp4",
		MimeType: "video/mp4",
	}
	if err := db.CreateAsset(h.DB, second); err != nil {
		t.Fatalf("create asset: %v", err)
	}

	one := 1
	campaignID = uuid.New().String()
	err := db.CreateCampaign(h.DB, &model.Campaign{
		ID: campaignID, AccountID: "acct-a", AssetID: firstID,
		Name: "press kit", MaxDownloads: &one, State: "READY",
	})
	if err != nil {
		t.Fatalf("create campaign: %v", err)
	}
	for i, aid := range []string{firstID, second.ID} {
		err := db.AddCampaignAsset(h.DB, &model.CampaignAsset{
			ID: uuid.New().String(), CampaignID: campaignID, AssetID: aid, SortOrder: i,
		})
		if err != nil {
			t.Fatalf("add campaign asset: %v", err)
		}
	}

	tokenID = uuid.New().String()
	err = db.CreateToken(h.DB, &model.DownloadToken{
		ID: tokenID, CampaignID: campaignID, RecipientID: recipientID,
		MaxDownloads: &one, State: "PENDING",
	})
	if err != nil {
		t.Fatalf("create token: %v", err)
	}
	firstRel := filepath.Join("watermarked", campaignID, tokenID, firstID+".mp4")
	if err := db.ActivateToken(h.DB, tokenID, firstRel, "sha", 5); err != nil {
		t.Fatalf("activate token: %v", err)
	}

	assets, err = db.ListCampaignAssets(h.DB, campaignID)
	if err != nil || len(assets) != 2 {
		t.Fatalf("list campaign assets: %v (%d)", err, len(assets))
	}
	for _, i := range written {
		full := filepath.Join(h.Cfg.DataDir, "watermarked", campaignID, tokenID, assets[i].ID+".mp4")
		if err := os.MkdirAll(filepath.Dir(full), 0755); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
		if err := os.WriteFile(full, []byte("file-"+assets[i].ID), 0644); err != nil {
			t.Fatalf("write file: %v", err)
		}
	}
	return tokenID, campaignID, assets
}

func downloadRequest(path string, params map[string]string) *http.Request {
	r := httptest.NewRequest(http.MethodGet, path, nil)
	r.RemoteAddr = "203.0.113.9:5555"
	rctx := chi.NewRouteContext()
	for k, v := range params {
		rctx.URLParams.Add(k, v)
	}
	return r.WithContext(context.WithValue(r.Context(), chi.RouteCtxKey, rctx))
}

func getAssetDownload(h *Handler, tokenID, idx string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	h.DownloadAssetFile(rec, downloadRequest("/d/"+tokenID+"/"+idx+"/file",
		map[string]string{"token": tokenID, "assetIdx": idx}))
	return rec
}

func getZipDownload(h *Handler, tokenID string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	h.DownloadZip(rec, downloadRequest("/d/"+tokenID+"/zip", map[string]string{"token": tokenID}))
	return rec
}

func TestServeAssetFileRefusesALinkSpentByAParallelRequest(t *testing.T) {
	h := newTestHandler(t)
	tokenID, campaignID, assets := seedMultiAssetToken(t, h, 0, 1)

	// Two requests both read the token while it was ACTIVE. The first one
	// has already counted its download.
	stale, err := db.GetToken(h.DB, tokenID)
	if err != nil {
		t.Fatalf("get token: %v", err)
	}
	campaign, err := db.GetCampaign(h.DB, campaignID)
	if err != nil {
		t.Fatalf("get campaign: %v", err)
	}
	if _, _, err := db.IncrementDownloadCount(h.DB, tokenID); err != nil {
		t.Fatalf("first download: %v", err)
	}

	// The second one still holds the ACTIVE token and must not get the file.
	rec := httptest.NewRecorder()
	h.serveAssetFile(rec, downloadRequest("/d/"+tokenID+"/1/file", nil), stale, campaign, assets[1])
	if rec.Code != http.StatusGone {
		t.Fatalf("status = %d, want 410", rec.Code)
	}
	if bytes.Contains(rec.Body.Bytes(), []byte("file-")) {
		t.Fatalf("the losing request was served the file: %q", rec.Body.String())
	}
	if count, _ := downloadCount(t, h, tokenID); count != 1 {
		t.Fatalf("download_count = %d, want 1", count)
	}
}

func TestDownloadAssetFileServesOnceThenRefuses(t *testing.T) {
	h := newTestHandler(t)
	tokenID, _, assets := seedMultiAssetToken(t, h, 0, 1)

	rec := getAssetDownload(h, tokenID, "1")
	if rec.Code != http.StatusOK {
		t.Fatalf("first download = %d, want 200", rec.Code)
	}
	if rec.Body.String() != "file-"+assets[1].ID {
		t.Fatalf("body = %q, want the second asset", rec.Body.String())
	}
	if count, state := downloadCount(t, h, tokenID); count != 1 || state != "CONSUMED" {
		t.Fatalf("after one download: count=%d state=%s, want 1/CONSUMED", count, state)
	}

	if rec := getAssetDownload(h, tokenID, "0"); rec.Code == http.StatusOK {
		t.Fatalf("second download returned 200 and %d bytes, want a refusal", rec.Body.Len())
	}
}

func TestDownloadAssetFileDoesNotCountAMissingFile(t *testing.T) {
	h := newTestHandler(t)
	// Asset 0 has no file yet. The token's legacy path points at that
	// same missing file, so nothing else can be served in its place.
	tokenID, _, _ := seedMultiAssetToken(t, h, 1)

	rec := getAssetDownload(h, tokenID, "0")
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503", rec.Code)
	}
	if count, state := downloadCount(t, h, tokenID); count != 0 || state != "ACTIVE" {
		t.Fatalf("count=%d state=%s, want 0/ACTIVE: a missing file must not burn the download", count, state)
	}
}

func TestDownloadZipServesBothFilesOnce(t *testing.T) {
	h := newTestHandler(t)
	tokenID, _, _ := seedMultiAssetToken(t, h, 0, 1)

	rec := getZipDownload(h, tokenID)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	zr, err := zip.NewReader(bytes.NewReader(rec.Body.Bytes()), int64(rec.Body.Len()))
	if err != nil {
		t.Fatalf("read zip: %v", err)
	}
	if len(zr.File) != 2 {
		t.Fatalf("zip has %d entries, want 2", len(zr.File))
	}
	if count, state := downloadCount(t, h, tokenID); count != 1 || state != "CONSUMED" {
		t.Fatalf("after the zip: count=%d state=%s, want 1/CONSUMED", count, state)
	}
	if rec := getZipDownload(h, tokenID); rec.Code == http.StatusOK {
		t.Fatalf("second zip returned 200, want a refusal")
	}
}

func TestDownloadZipDoesNotCountWhenAFileIsMissing(t *testing.T) {
	h := newTestHandler(t)
	tokenID, _, _ := seedMultiAssetToken(t, h, 1) // asset 0 has no file yet

	rec := getZipDownload(h, tokenID)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503", rec.Code)
	}
	if count, state := downloadCount(t, h, tokenID); count != 0 || state != "ACTIVE" {
		t.Fatalf("count=%d state=%s, want 0/ACTIVE: an incomplete zip must not burn the download", count, state)
	}
}

func TestMultiAssetDownloadRoutesSurviveADeletedCampaign(t *testing.T) {
	h := newTestHandler(t)
	tokenID, campaignID, _ := seedMultiAssetToken(t, h, 0, 1)

	// Drop the campaign but keep the token, as TestDownloadFileSurvivesADeletedCampaign does.
	for _, q := range []string{`PRAGMA foreign_keys=OFF`, `DELETE FROM campaigns WHERE id = '` + campaignID + `'`, `PRAGMA foreign_keys=ON`} {
		if _, err := h.DB.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}

	if rec := getAssetDownload(h, tokenID, "0"); rec.Code != http.StatusNotFound {
		t.Fatalf("asset file status = %d, want 404", rec.Code)
	}
	if rec := getZipDownload(h, tokenID); rec.Code != http.StatusNotFound {
		t.Fatalf("zip status = %d, want 404", rec.Code)
	}
	if count, _ := downloadCount(t, h, tokenID); count != 0 {
		t.Fatalf("download_count = %d, want 0", count)
	}
}
