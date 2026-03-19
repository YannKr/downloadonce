package handler

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"golang.org/x/crypto/bcrypt"
	"github.com/YannKr/downloadonce/internal/db"
	"github.com/YannKr/downloadonce/internal/model"
)

// accessCheckResult describes the outcome of an access control check.
type accessCheckResult struct {
	Allowed   bool
	DenyType  string // "ip", "window", "password", "otp"
	Message   string
	ShowPage  string // template to render (e.g. "download_password.html", "download_denied.html")
	PageData  map[string]interface{}
}

// checkAccessControls runs all access control checks for a campaign and returns
// the first failing check. Returns nil if all checks pass.
func (h *Handler) checkAccessControls(r *http.Request, token *model.DownloadToken, campaign *model.Campaign) *accessCheckResult {
	// 1. IP allowlist check
	if campaign.HasIPAllowlist() {
		clientIP := realIP(r)
		if !isIPAllowed(clientIP, campaign.IPAllowlist) {
			h.logAccessEvent(r, token, campaign, "access_denied_ip")
			return &accessCheckResult{
				Allowed:  false,
				DenyType: "ip",
				Message:  "This download is restricted to authorized networks.",
				ShowPage: "download_denied.html",
				PageData: map[string]interface{}{
					"Reason":   "This download is restricted to authorized networks.",
					"ClientIP": clientIP,
					"Campaign": campaign,
				},
			}
		}
	}

	// 2. Time-window check
	if campaign.HasAccessWindow() {
		now := time.Now().UTC()
		if campaign.AccessStart != nil && now.Before(*campaign.AccessStart) {
			h.logAccessEvent(r, token, campaign, "access_denied_window")
			return &accessCheckResult{
				Allowed:  false,
				DenyType: "window",
				Message:  "This download is not yet available.",
				ShowPage: "download_denied.html",
				PageData: map[string]interface{}{
					"Reason":      "This download is not yet available.",
					"AccessStart": campaign.AccessStart,
					"AccessEnd":   campaign.AccessEnd,
					"Campaign":    campaign,
				},
			}
		}
		if campaign.AccessEnd != nil && now.After(*campaign.AccessEnd) {
			h.logAccessEvent(r, token, campaign, "access_denied_window")
			return &accessCheckResult{
				Allowed:  false,
				DenyType: "window",
				Message:  "The access window for this download has closed.",
				ShowPage: "download_denied.html",
				PageData: map[string]interface{}{
					"Reason":      "The access window for this download has closed.",
					"AccessStart": campaign.AccessStart,
					"AccessEnd":   campaign.AccessEnd,
					"Campaign":    campaign,
				},
			}
		}
	}

	// 3. Password check
	if campaign.HasPasswordProtection() {
		if !h.hasValidPasswordSession(r, token.ID) {
			return &accessCheckResult{
				Allowed:  false,
				DenyType: "password",
				ShowPage: "download_password.html",
				PageData: map[string]interface{}{
					"TokenID":  token.ID,
					"Campaign": campaign,
				},
			}
		}
	}

	// 4. Email verification (OTP) — will be implemented in M2
	// (placeholder for enforcement order)

	return nil // all checks pass
}

// isIPAllowed checks if the client IP is within any of the CIDR ranges in the allowlist.
func isIPAllowed(clientIPStr, allowlistJSON string) bool {
	if allowlistJSON == "" || allowlistJSON == "[]" {
		return true
	}

	var cidrs []string
	if err := json.Unmarshal([]byte(allowlistJSON), &cidrs); err != nil {
		slog.Warn("invalid ip_allowlist JSON", "error", err)
		return true // fail open on malformed data
	}
	if len(cidrs) == 0 {
		return true
	}

	clientIP := net.ParseIP(clientIPStr)
	if clientIP == nil {
		slog.Warn("cannot parse client IP", "ip", clientIPStr)
		return false
	}

	for _, cidrStr := range cidrs {
		cidrStr = strings.TrimSpace(cidrStr)
		if cidrStr == "" {
			continue
		}
		// Support plain IP addresses (no /mask) by adding default mask
		if !strings.Contains(cidrStr, "/") {
			if strings.Contains(cidrStr, ":") {
				cidrStr += "/128"
			} else {
				cidrStr += "/32"
			}
		}
		_, network, err := net.ParseCIDR(cidrStr)
		if err != nil {
			slog.Warn("invalid CIDR in allowlist", "cidr", cidrStr, "error", err)
			continue
		}
		if network.Contains(clientIP) {
			return true
		}
	}
	return false
}

// Password session management using signed cookies

const passwordCookiePrefix = "downloadonce_dlauth_"
const passwordSessionDuration = 24 * time.Hour

func (h *Handler) passwordCookieName(tokenID string) string {
	short := tokenID
	if len(short) > 8 {
		short = short[:8]
	}
	return passwordCookiePrefix + short
}

func (h *Handler) hasValidPasswordSession(r *http.Request, tokenID string) bool {
	cookie, err := r.Cookie(h.passwordCookieName(tokenID))
	if err != nil {
		return false
	}
	return h.verifyPasswordCookie(cookie.Value, tokenID)
}

func (h *Handler) setPasswordSession(w http.ResponseWriter, tokenID string) {
	value := h.signPasswordCookie(tokenID)
	http.SetCookie(w, &http.Cookie{
		Name:     h.passwordCookieName(tokenID),
		Value:    value,
		Path:     "/d/" + tokenID,
		MaxAge:   int(passwordSessionDuration.Seconds()),
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   strings.HasPrefix(h.Cfg.BaseURL, "https"),
	})
}

func (h *Handler) signPasswordCookie(tokenID string) string {
	mac := hmac.New(sha256.New, []byte(h.Cfg.SessionSecret))
	mac.Write([]byte("dlauth:" + tokenID))
	return hex.EncodeToString(mac.Sum(nil))
}

func (h *Handler) verifyPasswordCookie(value, tokenID string) bool {
	expected := h.signPasswordCookie(tokenID)
	return hmac.Equal([]byte(value), []byte(expected))
}

// VerifyDownloadPassword handles POST /d/{token}/verify-password
func (h *Handler) VerifyDownloadPassword(w http.ResponseWriter, r *http.Request) {
	tokenStr := chi.URLParam(r, "token")
	token, err := db.GetToken(h.DB, tokenStr)
	if err != nil || token == nil {
		http.NotFound(w, r)
		return
	}

	campaign, _ := db.GetCampaign(h.DB, token.CampaignID)
	if campaign == nil || !campaign.HasPasswordProtection() {
		http.Redirect(w, r, "/d/"+tokenStr, http.StatusSeeOther)
		return
	}

	password := r.FormValue("password")
	if err := bcrypt.CompareHashAndPassword([]byte(campaign.DownloadPasswordHash), []byte(password)); err != nil {
		h.logAccessEvent(r, token, campaign, "access_denied_password")
		h.render(w, r, "download_password.html", PageData{
			Title: "Password Required",
			Error: "Incorrect password. Please try again.",
			Data: map[string]interface{}{
				"TokenID":  token.ID,
				"Campaign": campaign,
			},
		})
		return
	}

	h.logAccessEvent(r, token, campaign, "password_ok")
	h.setPasswordSession(w, token.ID)
	http.Redirect(w, r, "/d/"+tokenStr, http.StatusSeeOther)
}

// logAccessEvent records an access control event in download_events.
func (h *Handler) logAccessEvent(r *http.Request, token *model.DownloadToken, campaign *model.Campaign, eventType string) {
	event := &model.DownloadEvent{
		ID:          uuid.New().String(),
		TokenID:     token.ID,
		CampaignID:  token.CampaignID,
		RecipientID: token.RecipientID,
		AssetID:     campaign.AssetID,
		IPAddress:   realIP(r),
		UserAgent:   r.UserAgent(),
	}
	db.InsertDownloadEventWithType(h.DB, event, eventType)
}

// HashDownloadPassword hashes a plaintext password for storage.
func HashDownloadPassword(password string) (string, error) {
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		return "", err
	}
	return string(hash), nil
}

// ParseCIDRList validates and normalizes a CIDR list from user input.
func ParseCIDRList(input string) (string, error) {
	lines := strings.Split(input, "\n")
	var cidrs []string
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		// Add default mask for plain IPs
		if !strings.Contains(line, "/") {
			if strings.Contains(line, ":") {
				line += "/128"
			} else {
				line += "/32"
			}
		}
		_, _, err := net.ParseCIDR(line)
		if err != nil {
			return "", fmt.Errorf("invalid CIDR: %s", line)
		}
		cidrs = append(cidrs, line)
	}
	if len(cidrs) == 0 {
		return "", nil
	}
	data, err := json.Marshal(cidrs)
	return string(data), err
}

// GenerateOTP creates a 6-digit random OTP code.
func GenerateOTP() (string, error) {
	b := make([]byte, 3)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	// Convert to 6-digit number
	n := (int(b[0])<<16 | int(b[1])<<8 | int(b[2])) % 1000000
	return fmt.Sprintf("%06d", n), nil
}
