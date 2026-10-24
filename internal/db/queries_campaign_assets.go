package db

import (
	"database/sql"

	"github.com/YannKr/downloadonce/internal/model"
)

// AddCampaignAsset links an asset to a campaign at the given sort position.
func AddCampaignAsset(database *sql.DB, ca *model.CampaignAsset) error {
	_, err := database.Exec(
		`INSERT INTO campaign_assets (id, campaign_id, asset_id, sort_order)
		 VALUES (?, ?, ?, ?)`,
		ca.ID, ca.CampaignID, ca.AssetID, ca.SortOrder,
	)
	return err
}

// RemoveCampaignAsset removes an asset from a campaign.
func RemoveCampaignAsset(database *sql.DB, campaignID, assetID string) error {
	_, err := database.Exec(
		`DELETE FROM campaign_assets WHERE campaign_id = ? AND asset_id = ?`,
		campaignID, assetID,
	)
	return err
}

// ListCampaignAssets returns all assets linked to a campaign, ordered by sort_order.
func ListCampaignAssets(database *sql.DB, campaignID string) ([]model.Asset, error) {
	rows, err := database.Query(`
		SELECT a.id, a.account_id, a.title, a.asset_type, a.original_path,
		       a.file_size_bytes, a.sha256_original, a.mime_type,
		       a.duration_secs, a.resolution_w, a.resolution_h, a.page_count, a.created_at
		FROM campaign_assets ca
		JOIN assets a ON a.id = ca.asset_id
		WHERE ca.campaign_id = ?
		ORDER BY ca.sort_order ASC, ca.created_at ASC`, campaignID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var assets []model.Asset
	for rows.Next() {
		var a model.Asset
		var createdAt SQLiteTime
		if err := rows.Scan(
			&a.ID, &a.AccountID, &a.OriginalName, &a.AssetType, &a.OriginalPath,
			&a.FileSize, &a.SHA256, &a.MimeType,
			&a.Duration, &a.Width, &a.Height, &a.PageCount, &createdAt,
		); err != nil {
			return nil, err
		}
		a.CreatedAt = createdAt.Time
		assets = append(assets, a)
	}
	return assets, rows.Err()
}

// CountCampaignAssets returns the number of assets linked to a campaign.
func CountCampaignAssets(database *sql.DB, campaignID string) (int, error) {
	var count int
	err := database.QueryRow(
		`SELECT COUNT(*) FROM campaign_assets WHERE campaign_id = ?`, campaignID,
	).Scan(&count)
	return count, err
}

// AddCampaignAssetsTx adds multiple assets to a campaign within a transaction.
func AddCampaignAssetsTx(tx *sql.Tx, assets []model.CampaignAsset) error {
	for _, ca := range assets {
		_, err := tx.Exec(
			`INSERT INTO campaign_assets (id, campaign_id, asset_id, sort_order)
			 VALUES (?, ?, ?, ?)`,
			ca.ID, ca.CampaignID, ca.AssetID, ca.SortOrder,
		)
		if err != nil {
			return err
		}
	}
	return nil
}

// CopyCampaignAssetsTx copies the campaign_assets of one campaign to another
// within a transaction, but only the assets that accountID owns. The source
// campaign can hold an asset the copy's account does not own: an admin
// cloning another account's campaign, or a campaign created before asset
// ownership was checked. The clone must not inherit those.
func CopyCampaignAssetsTx(tx *sql.Tx, srcCampaignID, dstCampaignID, accountID string) error {
	_, err := tx.Exec(`
		INSERT INTO campaign_assets (id, campaign_id, asset_id, sort_order)
		SELECT lower(hex(randomblob(4)) || '-' || hex(randomblob(2)) || '-4' ||
		       substr(hex(randomblob(2)),2) || '-' ||
		       substr('89ab', abs(random()) % 4 + 1, 1) ||
		       substr(hex(randomblob(2)),2) || '-' || hex(randomblob(6))),
		       ?, ca.asset_id, ca.sort_order
		FROM campaign_assets ca
		JOIN assets a ON a.id = ca.asset_id
		WHERE ca.campaign_id = ? AND a.account_id = ?
		ORDER BY ca.sort_order ASC`,
		dstCampaignID, srcCampaignID, accountID,
	)
	return err
}

// UpdateCampaignAssetOrder updates the sort_order for a specific campaign_asset entry.
func UpdateCampaignAssetOrder(database *sql.DB, campaignID, assetID string, sortOrder int) error {
	_, err := database.Exec(
		`UPDATE campaign_assets SET sort_order = ? WHERE campaign_id = ? AND asset_id = ?`,
		sortOrder, campaignID, assetID,
	)
	return err
}
