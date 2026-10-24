package handler

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/YannKr/downloadonce/internal/auth"
	"github.com/YannKr/downloadonce/internal/db"
	"github.com/YannKr/downloadonce/internal/model"
)

// campaignAssetIDs returns the asset ids linked to a campaign, in order.
func campaignAssetIDs(t *testing.T, h *Handler, campaignID string) []string {
	t.Helper()
	assets, err := db.ListCampaignAssets(h.DB, campaignID)
	if err != nil {
		t.Fatalf("list campaign assets: %v", err)
	}
	ids := make([]string, len(assets))
	for i, a := range assets {
		ids[i] = a.ID
	}
	return ids
}

// multiAssetCampaign builds a READY campaign owned by owner that links each
// of assetIDs through campaign_assets, with one token for recipientID.
func multiAssetCampaign(t *testing.T, h *Handler, owner, recipientID string, assetIDs ...string) string {
	t.Helper()
	campaignID := uuid.New().String()
	err := db.CreateCampaign(h.DB, &model.Campaign{
		ID: campaignID, AccountID: owner, AssetID: assetIDs[0],
		Name: "source", State: "READY",
	})
	if err != nil {
		t.Fatalf("create campaign: %v", err)
	}
	for i, aid := range assetIDs {
		err := db.AddCampaignAsset(h.DB, &model.CampaignAsset{
			ID: uuid.New().String(), CampaignID: campaignID, AssetID: aid, SortOrder: i,
		})
		if err != nil {
			t.Fatalf("add campaign asset: %v", err)
		}
	}
	one := 1
	err = db.CreateToken(h.DB, &model.DownloadToken{
		ID: uuid.New().String(), CampaignID: campaignID, RecipientID: recipientID,
		MaxDownloads: &one, State: "ACTIVE",
	})
	if err != nil {
		t.Fatalf("create token: %v", err)
	}
	return campaignID
}

// cloneAs posts the clone form for campaignID as accountID with role and
// returns the id of the campaign the clone created. A non-empty assetID is
// sent as the form's asset_id.
func cloneAs(t *testing.T, h *Handler, accountID, role, campaignID, assetID string) string {
	t.Helper()
	form := url.Values{"name": {"copy"}}
	if assetID != "" {
		form.Set("asset_id", assetID)
	}
	r := httptest.NewRequest(http.MethodPost, "/campaigns/"+campaignID+"/clone",
		strings.NewReader(form.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rctx := chi.NewRouteContext()
	rctx.URLParams.Add("id", campaignID)
	ctx := context.WithValue(r.Context(), chi.RouteCtxKey, rctx)
	ctx = auth.ContextWithAccountAndRole(ctx, accountID, role, "tester")
	rec := httptest.NewRecorder()
	h.CampaignClone(rec, r.WithContext(ctx))
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("clone status = %d, want 303. Body: %s", rec.Code, rec.Body.String())
	}
	cloneID := strings.TrimPrefix(rec.Header().Get("Location"), "/campaigns/")
	if cloneID == "" || cloneID == campaignID {
		t.Fatalf("clone redirect = %q, want the new campaign", rec.Header().Get("Location"))
	}
	return cloneID
}

func TestCampaignCloneCopiesOnlyAssetsTheAccountOwns(t *testing.T) {
	h := newTestHandler(t)
	assetA, recipientA := seedAccountAssetRecipient(t, h.DB, "acct-a")
	assetB, _ := seedAccountAssetRecipient(t, h.DB, "acct-b")

	// acct-a's campaign links acct-b's asset as its second file: the state a
	// campaign created before asset ownership was checked is left in.
	src := multiAssetCampaign(t, h, "acct-a", recipientA, assetA, assetB)

	clone := cloneAs(t, h, "acct-a", "member", src, "")

	got := campaignAssetIDs(t, h, clone)
	for _, id := range got {
		if id == assetB {
			t.Fatalf("clone %s was linked to acct-b's asset %s", clone, assetB)
		}
	}
	// The owner's own asset is still copied.
	if len(got) != 1 || got[0] != assetA {
		t.Fatalf("clone assets = %v, want [%s]", got, assetA)
	}
}

func TestAdminCampaignCloneLeavesOutAnotherAccountsAssets(t *testing.T) {
	h := newTestHandler(t)
	assetA, recipientA := seedAccountAssetRecipient(t, h.DB, "acct-a")
	assetAdmin, _ := seedAccountAssetRecipient(t, h.DB, "acct-admin")

	src := multiAssetCampaign(t, h, "acct-a", recipientA, assetA)

	// The admin override lets acct-admin clone acct-a's campaign onto its
	// own asset. The clone is acct-admin's, so acct-a's file must not come
	// with it: publishing reads campaign_assets before the legacy asset_id.
	clone := cloneAs(t, h, "acct-admin", "admin", src, assetAdmin)

	for _, id := range campaignAssetIDs(t, h, clone) {
		if id == assetA {
			t.Fatalf("admin's clone %s was linked to acct-a's asset %s", clone, assetA)
		}
	}
}

func TestAPICampaignCreateRejectsAnotherAccountsAssetInAssetIDs(t *testing.T) {
	h := newTestHandler(t)
	assetA, _ := seedAccountAssetRecipient(t, h.DB, "acct-a")
	assetB, recipientB := seedAccountAssetRecipient(t, h.DB, "acct-b")

	// acct-b names its own asset first, so a check on the first id alone
	// would pass.
	rec := postCampaign(t, h, "acct-b", `{
		"name": "own file plus acct-a's",
		"asset_ids": ["`+assetB+`", "`+assetA+`"],
		"recipient_ids": ["`+recipientB+`"]
	}`)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404. Body: %s", rec.Code, rec.Body.String())
	}

	campaigns, err := db.ListCampaigns(h.DB, "acct-b", false, false)
	if err != nil {
		t.Fatalf("list campaigns: %v", err)
	}
	if len(campaigns) != 0 {
		t.Fatalf("acct-b has %d campaigns after a refused create, want 0", len(campaigns))
	}
}

func postCampaignForm(t *testing.T, h *Handler, accountID string, form url.Values) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(http.MethodPost, "/campaigns/new", strings.NewReader(form.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r = r.WithContext(auth.ContextWithAccountAndRole(r.Context(), accountID, "member", "tester"))
	rec := httptest.NewRecorder()
	h.CampaignCreate(rec, r)
	return rec
}

func TestCampaignCreateLeavesOutAnotherAccountsAsset(t *testing.T) {
	h := newTestHandler(t)
	assetA, recipientA := seedAccountAssetRecipient(t, h.DB, "acct-a")
	assetB, _ := seedAccountAssetRecipient(t, h.DB, "acct-b")

	rec := postCampaignForm(t, h, "acct-a", url.Values{
		"name":          {"own file plus acct-b's"},
		"asset_ids":     {assetA, assetB},
		"recipient_ids": {recipientA},
	})
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("status = %d, want 303. Body: %s", rec.Code, rec.Body.String())
	}
	campaignID := strings.TrimPrefix(rec.Header().Get("Location"), "/campaigns/")

	got := campaignAssetIDs(t, h, campaignID)
	if len(got) != 1 || got[0] != assetA {
		t.Fatalf("campaign assets = %v, want only acct-a's [%s]", got, assetA)
	}
}

func TestCampaignCreateRefusesOnlyAnotherAccountsAsset(t *testing.T) {
	h := newTestHandler(t)
	_, recipientA := seedAccountAssetRecipient(t, h.DB, "acct-a")
	assetB, _ := seedAccountAssetRecipient(t, h.DB, "acct-b")

	rec := postCampaignForm(t, h, "acct-a", url.Values{
		"name":          {"acct-b's file only"},
		"asset_ids":     {assetB},
		"recipient_ids": {recipientA},
	})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400. Body: %s", rec.Code, rec.Body.String())
	}

	campaigns, err := db.ListCampaigns(h.DB, "acct-a", false, false)
	if err != nil {
		t.Fatalf("list campaigns: %v", err)
	}
	if len(campaigns) != 0 {
		t.Fatalf("acct-a has %d campaigns after a refused create, want 0", len(campaigns))
	}
}
