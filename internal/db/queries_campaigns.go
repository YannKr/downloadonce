package db

import (
	"database/sql"
	"log/slog"
	"time"

	"github.com/YannKr/downloadonce/internal/model"
	"github.com/google/uuid"
)

func CreateCampaign(database *sql.DB, c *model.Campaign) error {
	var expiresAt, accessStart, accessEnd *string
	if c.ExpiresAt != nil {
		s := c.ExpiresAt.UTC().Format(time.RFC3339)
		expiresAt = &s
	}
	if c.AccessStart != nil {
		s := c.AccessStart.UTC().Format(time.RFC3339)
		accessStart = &s
	}
	if c.AccessEnd != nil {
		s := c.AccessEnd.UTC().Format(time.RFC3339)
		accessEnd = &s
	}
	_, err := database.Exec(
		`INSERT INTO campaigns (id, account_id, asset_id, name, max_downloads, expires_at,
		  visible_wm, invisible_wm, state, download_password_hash, ip_allowlist,
		  access_start, access_end, require_email_verify, campaign_message)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		c.ID, c.AccountID, c.AssetID, c.Name, c.MaxDownloads, expiresAt,
		boolToInt(c.VisibleWM), boolToInt(c.InvisibleWM), c.State,
		nilIfEmpty(c.DownloadPasswordHash), nilIfEmpty(c.IPAllowlist),
		accessStart, accessEnd, boolToInt(c.RequireEmailVerify),
		nilIfEmpty(c.CampaignMessage),
	)
	return err
}

func nilIfEmpty(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func GetCampaign(database *sql.DB, id string) (*model.Campaign, error) {
	c := &model.Campaign{}
	var visibleWM, invisibleWM, requireEmailVerify int
	var expiresAt, publishedAt, accessStart, accessEnd *string
	var passwordHash, ipAllowlist *string
	var createdAt SQLiteTime
	var campaignMessage *string
	err := database.QueryRow(
		`SELECT id, account_id, asset_id, name, max_downloads, expires_at,
		  visible_wm, invisible_wm, state, created_at, published_at,
		  download_password_hash, ip_allowlist, access_start, access_end, require_email_verify,
		  campaign_message
		 FROM campaigns WHERE id = ?`, id,
	).Scan(&c.ID, &c.AccountID, &c.AssetID, &c.Name, &c.MaxDownloads, &expiresAt,
		&visibleWM, &invisibleWM, &c.State, &createdAt, &publishedAt,
		&passwordHash, &ipAllowlist, &accessStart, &accessEnd, &requireEmailVerify,
		&campaignMessage)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	c.CreatedAt = createdAt.Time
	c.VisibleWM = visibleWM != 0
	c.InvisibleWM = invisibleWM != 0
	c.RequireEmailVerify = requireEmailVerify != 0
	if passwordHash != nil {
		c.DownloadPasswordHash = *passwordHash
	}
	if ipAllowlist != nil {
		c.IPAllowlist = *ipAllowlist
	}
	if expiresAt != nil {
		t, _ := time.Parse(time.RFC3339, *expiresAt)
		c.ExpiresAt = &t
	}
	if publishedAt != nil {
		t, _ := time.Parse(time.RFC3339, *publishedAt)
		c.PublishedAt = &t
	}
	if accessStart != nil {
		t, _ := time.Parse(time.RFC3339, *accessStart)
		c.AccessStart = &t
	}
	if accessEnd != nil {
		t, _ := time.Parse(time.RFC3339, *accessEnd)
		c.AccessEnd = &t
	}
	if campaignMessage != nil {
		c.CampaignMessage = *campaignMessage
	}
	return c, nil
}

func ListCampaigns(database *sql.DB, accountID string, showAll bool, showArchived bool) ([]model.CampaignSummary, error) {
	query := `
		SELECT c.id, c.account_id, c.asset_id, c.name, c.max_downloads, c.expires_at,
		  c.visible_wm, c.invisible_wm, c.state, c.created_at, c.published_at,
		  COALESCE(a.title, '(multiple)') AS asset_name,
		  COALESCE(a.asset_type, 'mixed') AS asset_type,
		  (SELECT COUNT(*) FROM campaign_assets WHERE campaign_id = c.id) AS asset_count,
		  (SELECT COUNT(*) FROM download_tokens WHERE campaign_id = c.id) AS recipient_count,
		  (SELECT COUNT(DISTINCT de.token_id) FROM download_events de
		    JOIN download_tokens dt ON dt.id = de.token_id WHERE dt.campaign_id = c.id AND de.event_type = 'download') AS downloaded_count,
		  (SELECT COUNT(*) FROM jobs WHERE campaign_id = c.id) AS jobs_total,
		  (SELECT COUNT(*) FROM jobs WHERE campaign_id = c.id AND state = 'COMPLETED') AS jobs_completed,
		  (SELECT COUNT(*) FROM jobs WHERE campaign_id = c.id AND state = 'FAILED') AS jobs_failed,
		  acc.name AS creator_name
		FROM campaigns c
		LEFT JOIN assets a ON a.id = c.asset_id
		JOIN accounts acc ON acc.id = c.account_id`

	archivedFilter := ` AND c.state != 'ARCHIVED'`
	if showArchived {
		archivedFilter = ` AND c.state = 'ARCHIVED'`
	}

	var rows *sql.Rows
	var err error
	if showAll {
		query += ` WHERE 1=1` + archivedFilter + ` ORDER BY c.created_at DESC`
		rows, err = database.Query(query)
	} else {
		query += ` WHERE c.account_id = ?` + archivedFilter + ` ORDER BY c.created_at DESC`
		rows, err = database.Query(query, accountID)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var campaigns []model.CampaignSummary
	for rows.Next() {
		var cs model.CampaignSummary
		var visibleWM, invisibleWM int
		var expiresAt, publishedAt *string
		var createdAt SQLiteTime
		err := rows.Scan(
			&cs.ID, &cs.AccountID, &cs.AssetID, &cs.Name, &cs.MaxDownloads, &expiresAt,
			&visibleWM, &invisibleWM, &cs.State, &createdAt, &publishedAt,
			&cs.AssetName, &cs.AssetType, &cs.AssetCount,
			&cs.RecipientCount, &cs.DownloadedCount,
			&cs.JobsTotal, &cs.JobsCompleted, &cs.JobsFailed,
			&cs.CreatorName,
		)
		if err != nil {
			return nil, err
		}
		cs.CreatedAt = createdAt.Time
		cs.VisibleWM = visibleWM != 0
		cs.InvisibleWM = invisibleWM != 0
		if expiresAt != nil {
			t, _ := time.Parse(time.RFC3339, *expiresAt)
			cs.ExpiresAt = &t
		}
		if publishedAt != nil {
			t, _ := time.Parse(time.RFC3339, *publishedAt)
			cs.PublishedAt = &t
		}
		campaigns = append(campaigns, cs)
	}
	return campaigns, rows.Err()
}

func UpdateCampaignState(database *sql.DB, id, state string) error {
	_, err := database.Exec(`UPDATE campaigns SET state = ? WHERE id = ?`, state, id)
	return err
}

func SetCampaignPublished(database *sql.DB, id string) error {
	_, err := database.Exec(
		`UPDATE campaigns SET state = 'PROCESSING', published_at = strftime('%Y-%m-%dT%H:%M:%fZ', 'now') WHERE id = ?`,
		id,
	)
	return err
}

func SetCampaignReady(database *sql.DB, id string) error {
	_, err := database.Exec(
		`UPDATE campaigns SET state = 'READY' WHERE id = ?`,
		id,
	)
	return err
}

func SetCampaignPublishedReady(database *sql.DB, id string) error {
	_, err := database.Exec(
		`UPDATE campaigns SET state = 'READY', published_at = strftime('%Y-%m-%dT%H:%M:%fZ', 'now') WHERE id = ?`,
		id,
	)
	return err
}

func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

func ListExpiredCampaigns(database *sql.DB) ([]model.Campaign, error) {
	rows, err := database.Query(`
		SELECT id, account_id, asset_id, name, max_downloads, expires_at,
		  visible_wm, invisible_wm, state, created_at, published_at
		FROM campaigns
		WHERE expires_at IS NOT NULL
		  AND expires_at < strftime('%Y-%m-%dT%H:%M:%fZ', 'now')
		  AND state != 'EXPIRED'`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var campaigns []model.Campaign
	for rows.Next() {
		var c model.Campaign
		var visibleWM, invisibleWM int
		var expiresAt, publishedAt *string
		var createdAt SQLiteTime
		if err := rows.Scan(&c.ID, &c.AccountID, &c.AssetID, &c.Name, &c.MaxDownloads, &expiresAt,
			&visibleWM, &invisibleWM, &c.State, &createdAt, &publishedAt); err != nil {
			return nil, err
		}
		c.CreatedAt = createdAt.Time
		c.VisibleWM = visibleWM != 0
		c.InvisibleWM = invisibleWM != 0
		if expiresAt != nil {
			t, _ := time.Parse(time.RFC3339, *expiresAt)
			c.ExpiresAt = &t
		}
		if publishedAt != nil {
			t, _ := time.Parse(time.RFC3339, *publishedAt)
			c.PublishedAt = &t
		}
		campaigns = append(campaigns, c)
	}
	return campaigns, rows.Err()
}

func ArchiveCampaign(database *sql.DB, id string) error {
	_, err := database.Exec(`UPDATE campaigns SET state = 'ARCHIVED' WHERE id = ?`, id)
	return err
}

func ExpireCampaignAndTokens(database *sql.DB, campaignID string) error {
	_, err := database.Exec(`UPDATE campaigns SET state = 'EXPIRED' WHERE id = ?`, campaignID)
	if err != nil {
		return err
	}
	_, err = database.Exec(`UPDATE download_tokens SET state = 'EXPIRED' WHERE campaign_id = ? AND state IN ('PENDING', 'ACTIVE')`, campaignID)
	return err
}

// CloneCampaign creates a new DRAFT campaign and its PENDING tokens inside a
// single transaction. Also copies the campaign_assets of the source campaign
// that the new campaign's account owns.
func CloneCampaign(database *sql.DB, newCampaign *model.Campaign, recipientIDs []string, srcCampaignID string) (skipped int, err error) {
	tx, err := database.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()

	var expiresAt *string
	if newCampaign.ExpiresAt != nil {
		s := newCampaign.ExpiresAt.UTC().Format(time.RFC3339)
		expiresAt = &s
	}

	var accessStart, accessEnd *string
	if newCampaign.AccessStart != nil {
		s := newCampaign.AccessStart.UTC().Format(time.RFC3339)
		accessStart = &s
	}
	if newCampaign.AccessEnd != nil {
		s := newCampaign.AccessEnd.UTC().Format(time.RFC3339)
		accessEnd = &s
	}

	_, err = tx.Exec(
		`INSERT INTO campaigns (id, account_id, asset_id, name, max_downloads, expires_at,
		  visible_wm, invisible_wm, state, download_password_hash, ip_allowlist,
		  access_start, access_end, require_email_verify, campaign_message)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, 'DRAFT', ?, ?, ?, ?, ?, ?)`,
		newCampaign.ID, newCampaign.AccountID, newCampaign.AssetID,
		newCampaign.Name, newCampaign.MaxDownloads, expiresAt,
		boolToInt(newCampaign.VisibleWM), boolToInt(newCampaign.InvisibleWM),
		nilIfEmpty(newCampaign.DownloadPasswordHash), nilIfEmpty(newCampaign.IPAllowlist),
		accessStart, accessEnd, boolToInt(newCampaign.RequireEmailVerify),
		nilIfEmpty(newCampaign.CampaignMessage),
	)
	if err != nil {
		return 0, err
	}

	// Copy campaign_assets from source campaign
	if srcCampaignID != "" {
		if err := CopyCampaignAssetsTx(tx, srcCampaignID, newCampaign.ID, newCampaign.AccountID); err != nil {
			slog.Warn("clone: copy campaign assets failed", "error", err)
		}
	}

	for _, rid := range recipientIDs {
		tokenID := uuid.New().String()
		_, terr := tx.Exec(
			`INSERT INTO download_tokens (id, campaign_id, recipient_id, max_downloads, state, expires_at)
			 VALUES (?, ?, ?, ?, 'PENDING', ?)`,
			tokenID, newCampaign.ID, rid, newCampaign.MaxDownloads, expiresAt,
		)
		if terr != nil {
			skipped++
			slog.Warn("clone: skip recipient", "recipient_id", rid, "error", terr)
		}
	}

	return skipped, tx.Commit()
}
