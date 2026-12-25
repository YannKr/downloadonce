package handler

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/YannKr/downloadonce/internal/auth"
	"github.com/YannKr/downloadonce/internal/db"
	"github.com/YannKr/downloadonce/internal/model"
)

// The page calls methods on a Campaign held by value. It once failed halfway
// through, after a 200 had been sent.
func TestCampaignDetailRenders(t *testing.T) {
	h := newTestHandler(t)
	assetID, recipientID := seedAccountAssetRecipient(t, h.DB, "acct-a")
	c := &model.Campaign{ID: uuid.New().String(), AccountID: "acct-a", AssetID: assetID, Name: "campaign", State: "READY", DownloadPasswordHash: "x"}
	if err := db.CreateCampaign(h.DB, c); err != nil {
		t.Fatal(err)
	}
	if err := db.CreateToken(h.DB, &model.DownloadToken{ID: uuid.New().String(), CampaignID: c.ID, RecipientID: recipientID, State: "ACTIVE"}); err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest(http.MethodGet, "/campaigns/"+c.ID, nil)
	rctx := chi.NewRouteContext()
	rctx.URLParams.Add("id", c.ID)
	ctx := context.WithValue(r.Context(), chi.RouteCtxKey, rctx)
	rec := httptest.NewRecorder()
	h.CampaignDetail(rec, r.WithContext(auth.ContextWithAccountAndRole(ctx, "acct-a", "member", "A")))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "</html>") || !strings.Contains(rec.Body.String(), "Password") {
		t.Fatalf("status %d, body:\n%s", rec.Code, rec.Body)
	}
}
