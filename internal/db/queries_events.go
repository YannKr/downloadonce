package db

import (
	"database/sql"
	"time"

	"github.com/YannKr/downloadonce/internal/model"
)

func InsertDownloadEvent(database *sql.DB, e *model.DownloadEvent) error {
	_, err := database.Exec(
		`INSERT INTO download_events (id, token_id, campaign_id, recipient_id, asset_id, ip_address, user_agent)
		 VALUES (?, ?, ?, ?, ?, ?, ?)`,
		e.ID, e.TokenID, e.CampaignID, e.RecipientID, e.AssetID, e.IPAddress, e.UserAgent,
	)
	return err
}

func InsertDownloadEventWithType(database *sql.DB, e *model.DownloadEvent, eventType string) error {
	_, err := database.Exec(
		`INSERT INTO download_events (id, token_id, campaign_id, recipient_id, asset_id, ip_address, user_agent, event_type)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		e.ID, e.TokenID, e.CampaignID, e.RecipientID, e.AssetID, e.IPAddress, e.UserAgent, eventType,
	)
	return err
}

// HasRecentDownload reports whether this client already started downloading the
// file through this token since the given time.
func HasRecentDownload(database *sql.DB, tokenID, assetID, ip, userAgent string, since time.Time) (bool, error) {
	var found bool
	err := database.QueryRow(`
		SELECT EXISTS (
			SELECT 1 FROM download_events
			WHERE token_id = ? AND asset_id = ? AND ip_address = ? AND user_agent = ?
			  AND event_type = 'download' AND downloaded_at >= ?
		)`, tokenID, assetID, ip, userAgent, since.UTC().Format("2006-01-02T15:04:05.000Z"),
	).Scan(&found)
	return found, err
}

func ListDownloadEventsByToken(database *sql.DB, tokenID string) ([]model.DownloadEvent, error) {
	rows, err := database.Query(
		`SELECT id, token_id, campaign_id, recipient_id, asset_id, ip_address, user_agent, downloaded_at
		 FROM download_events WHERE token_id = ? AND event_type = 'download' ORDER BY downloaded_at DESC`, tokenID,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var events []model.DownloadEvent
	for rows.Next() {
		var e model.DownloadEvent
		var createdAt SQLiteTime
		if err := rows.Scan(&e.ID, &e.TokenID, &e.CampaignID, &e.RecipientID,
			&e.AssetID, &e.IPAddress, &e.UserAgent, &createdAt); err != nil {
			return nil, err
		}
		e.CreatedAt = createdAt.Time
		events = append(events, e)
	}
	return events, rows.Err()
}

func ListRecentDownloadEvents(database *sql.DB, accountID string, limit int) ([]model.DownloadEvent, error) {
	rows, err := database.Query(`
		SELECT de.id, de.token_id, de.campaign_id, de.recipient_id, de.asset_id,
		  de.ip_address, de.user_agent, de.downloaded_at
		FROM download_events de
		JOIN campaigns c ON c.id = de.campaign_id
		WHERE c.account_id = ? AND de.event_type = 'download'
		ORDER BY de.downloaded_at DESC
		LIMIT ?`, accountID, limit,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var events []model.DownloadEvent
	for rows.Next() {
		var e model.DownloadEvent
		var createdAt SQLiteTime
		if err := rows.Scan(&e.ID, &e.TokenID, &e.CampaignID, &e.RecipientID,
			&e.AssetID, &e.IPAddress, &e.UserAgent, &createdAt); err != nil {
			return nil, err
		}
		e.CreatedAt = createdAt.Time
		events = append(events, e)
	}
	return events, rows.Err()
}
