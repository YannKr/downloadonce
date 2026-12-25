package db

import (
	"database/sql"

	"github.com/YannKr/downloadonce/internal/model"
)

func CreateAccount(database *sql.DB, a *model.Account) error {
	enabled := 0
	if a.Enabled {
		enabled = 1
	}
	_, err := database.Exec(
		`INSERT INTO accounts (id, email, name, password_hash, role, enabled) VALUES (?, ?, ?, ?, ?, ?)`,
		a.ID, a.Email, a.Name, a.PasswordHash, a.Role, enabled,
	)
	return err
}

func scanAccount(a *model.Account, createdAt *SQLiteTime, enabled, notifyOnDl *int, brandLogoPath, brandName *string) {
	a.CreatedAt = createdAt.Time
	a.Enabled = *enabled != 0
	a.NotifyOnDownload = *notifyOnDl != 0
	if brandLogoPath != nil {
		a.BrandLogoPath = *brandLogoPath
	}
	if brandName != nil {
		a.BrandName = *brandName
	}
}

const accountSelectCols = `id, email, name, password_hash, role, enabled, notify_on_download,
	  brand_logo_path, brand_color, brand_accent, brand_name, brand_footer, created_at`

func GetAccountByEmail(database *sql.DB, email string) (*model.Account, error) {
	a := &model.Account{}
	var createdAt SQLiteTime
	var enabled, notifyOnDl int
	var brandLogoPath, brandName *string
	err := database.QueryRow(
		`SELECT `+accountSelectCols+` FROM accounts WHERE email = ?`, email,
	).Scan(&a.ID, &a.Email, &a.Name, &a.PasswordHash, &a.Role, &enabled, &notifyOnDl,
		&brandLogoPath, &a.BrandColor, &a.BrandAccent, &brandName, &a.BrandFooter, &createdAt)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	scanAccount(a, &createdAt, &enabled, &notifyOnDl, brandLogoPath, brandName)
	return a, err
}

func GetAccountByID(database *sql.DB, id string) (*model.Account, error) {
	a := &model.Account{}
	var createdAt SQLiteTime
	var enabled, notifyOnDl int
	var brandLogoPath, brandName *string
	err := database.QueryRow(
		`SELECT `+accountSelectCols+` FROM accounts WHERE id = ?`, id,
	).Scan(&a.ID, &a.Email, &a.Name, &a.PasswordHash, &a.Role, &enabled, &notifyOnDl,
		&brandLogoPath, &a.BrandColor, &a.BrandAccent, &brandName, &a.BrandFooter, &createdAt)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	scanAccount(a, &createdAt, &enabled, &notifyOnDl, brandLogoPath, brandName)
	return a, err
}

// UpdateAccountBranding saves branding settings for an account.
func UpdateAccountBranding(database *sql.DB, id string, color, accent, name, footer string) error {
	_, err := database.Exec(
		`UPDATE accounts SET brand_color = ?, brand_accent = ?, brand_name = ?, brand_footer = ? WHERE id = ?`,
		color, accent, name, footer, id,
	)
	return err
}

// UpdateAccountBrandLogo sets the logo path for an account.
func UpdateAccountBrandLogo(database *sql.DB, id, path string) error {
	_, err := database.Exec(`UPDATE accounts SET brand_logo_path = ? WHERE id = ?`, path, id)
	return err
}

func AccountExists(database *sql.DB) (bool, error) {
	var count int
	err := database.QueryRow(`SELECT COUNT(*) FROM accounts`).Scan(&count)
	return count > 0, err
}

func ListAccounts(database *sql.DB) ([]model.Account, error) {
	rows, err := database.Query(
		`SELECT ` + accountSelectCols + ` FROM accounts ORDER BY created_at ASC`,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var accounts []model.Account
	for rows.Next() {
		var a model.Account
		var createdAt SQLiteTime
		var enabled, notifyOnDl int
		var brandLogoPath, brandName *string
		if err := rows.Scan(&a.ID, &a.Email, &a.Name, &a.PasswordHash, &a.Role, &enabled, &notifyOnDl,
			&brandLogoPath, &a.BrandColor, &a.BrandAccent, &brandName, &a.BrandFooter, &createdAt); err != nil {
			return nil, err
		}
		scanAccount(&a, &createdAt, &enabled, &notifyOnDl, brandLogoPath, brandName)
		accounts = append(accounts, a)
	}
	return accounts, rows.Err()
}

func UpdateAccountRole(database *sql.DB, id, role string) error {
	_, err := database.Exec(`UPDATE accounts SET role = ? WHERE id = ?`, role, id)
	return err
}

func UpdateAccountEnabled(database *sql.DB, id string, enabled bool) error {
	v := 0
	if enabled {
		v = 1
	}
	_, err := database.Exec(`UPDATE accounts SET enabled = ? WHERE id = ?`, v, id)
	return err
}

func UpdateAccountNotifyOnDownload(database *sql.DB, id string, notify bool) error {
	v := 0
	if notify {
		v = 1
	}
	_, err := database.Exec(`UPDATE accounts SET notify_on_download = ? WHERE id = ?`, v, id)
	return err
}

func DeleteAccount(database *sql.DB, id string) error {
	_, err := database.Exec(`DELETE FROM accounts WHERE id = ?`, id)
	return err
}

func DeleteSessionsByAccount(database *sql.DB, accountID string) error {
	_, err := database.Exec(`DELETE FROM sessions WHERE account_id = ?`, accountID)
	return err
}
