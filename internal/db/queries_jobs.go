package db

import (
	"database/sql"
	"time"

	"github.com/YannKr/downloadonce/internal/model"
)

func EnqueueJob(database *sql.DB, j *model.Job) error {
	_, err := database.Exec(
		`INSERT INTO jobs (id, job_type, campaign_id, token_id, asset_id, state) VALUES (?, ?, ?, ?, ?, 'PENDING')`,
		j.ID, j.JobType, j.CampaignID, j.TokenID, j.AssetID,
	)
	return err
}

func EnqueueDetectJob(database *sql.DB, id, accountID, inputPath, jobType string) error {
	_, err := database.Exec(
		`INSERT INTO jobs (id, job_type, campaign_id, token_id, state, input_path)
		 VALUES (?, ?, ?, ?, 'PENDING', ?)`,
		id, jobType, accountID, "", inputPath,
	)
	return err
}

func ClaimNextJob(database *sql.DB, jobTypes []string) (*model.Job, error) {
	if len(jobTypes) == 0 {
		return nil, nil
	}

	// Build placeholder string for IN clause
	query := `
		UPDATE jobs
		SET state = 'RUNNING', started_at = strftime('%Y-%m-%dT%H:%M:%fZ', 'now')
		WHERE id = (
			SELECT id FROM jobs
			WHERE state = 'PENDING' AND job_type IN (`

	args := make([]interface{}, len(jobTypes))
	for i, jt := range jobTypes {
		if i > 0 {
			query += ","
		}
		query += "?"
		args[i] = jt
	}
	query += `) AND (next_retry_at IS NULL OR next_retry_at <= strftime('%Y-%m-%dT%H:%M:%fZ', 'now'))
			ORDER BY job_type = 'detect' DESC, created_at ASC LIMIT 1
		)
		RETURNING id, job_type, campaign_id, token_id, COALESCE(asset_id, ''), state, progress,
		          COALESCE(input_path, ''), COALESCE(result_data, ''),
		          retry_count, created_at, started_at`

	j := &model.Job{}
	var createdAt, startedAt SQLiteTime
	err := database.QueryRow(query, args...).Scan(
		&j.ID, &j.JobType, &j.CampaignID, &j.TokenID, &j.AssetID,
		&j.State, &j.Progress, &j.InputPath, &j.ResultData,
		&j.RetryCount, &createdAt, &startedAt,
	)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	j.CreatedAt = createdAt.Time
	j.StartedAt = &startedAt.Time
	return j, nil
}

func CompleteJob(database *sql.DB, id string) error {
	_, err := database.Exec(
		`UPDATE jobs SET state = 'COMPLETED', progress = 100, completed_at = strftime('%Y-%m-%dT%H:%M:%fZ', 'now')
		 WHERE id = ?`, id,
	)
	return err
}

func FailJob(database *sql.DB, id, errorMsg string) error {
	_, err := database.Exec(
		`UPDATE jobs SET state = 'FAILED', error_message = ?, completed_at = strftime('%Y-%m-%dT%H:%M:%fZ', 'now'),
		 next_retry_at = NULL
		 WHERE id = ?`, errorMsg, id,
	)
	return err
}

// RetryOrFailJob checks if a job has retries remaining. If so, it resets the
// job to PENDING with a backoff delay. Otherwise it marks it FAILED.
// Returns true if the job was retried (re-queued), false if it was failed.
func RetryOrFailJob(database *sql.DB, id, errorMsg string, delay time.Duration) (retried bool, err error) {
	var retryCount, maxRetries int
	err = database.QueryRow(`SELECT retry_count, max_retries FROM jobs WHERE id = ?`, id).Scan(&retryCount, &maxRetries)
	if err != nil {
		return false, err
	}

	if retryCount+1 > maxRetries {
		// Exhausted retries — mark as permanently failed
		_, err = database.Exec(
			`UPDATE jobs SET state = 'FAILED', error_message = ?,
			 completed_at = strftime('%Y-%m-%dT%H:%M:%fZ', 'now'), next_retry_at = NULL
			 WHERE id = ?`, errorMsg, id,
		)
		return false, err
	}

	// Re-queue with backoff
	nextRetry := time.Now().UTC().Add(delay).Format("2006-01-02T15:04:05.000Z")
	_, err = database.Exec(
		`UPDATE jobs SET state = 'PENDING', retry_count = retry_count + 1,
		 next_retry_at = ?, progress = 0, error_message = ?,
		 started_at = NULL, completed_at = NULL
		 WHERE id = ?`, nextRetry, errorMsg, id,
	)
	return err == nil, err
}

// RetryFailedJobs queues the token's failed files again with a fresh retry
// count, and returns how many there were. A file with a newer job that is
// waiting, running or done is left alone. The campaign is part of the condition
// because both ids come from the request.
func RetryFailedJobs(database *sql.DB, tokenID, campaignID string) (int, error) {
	res, err := database.Exec(
		`UPDATE jobs SET state = 'PENDING', retry_count = 0, max_retries = 3,
		 next_retry_at = NULL, progress = 0, error_message = NULL,
		 started_at = NULL, completed_at = NULL
		 WHERE id IN (
		   SELECT MAX(j.id) FROM jobs j
		   WHERE j.token_id = ? AND j.campaign_id = ? AND j.state = 'FAILED'
		     AND NOT EXISTS (
		       SELECT 1 FROM jobs o
		       WHERE o.token_id = j.token_id AND COALESCE(o.asset_id, '') = COALESCE(j.asset_id, '') AND o.state != 'FAILED'
		     )
		   GROUP BY COALESCE(j.asset_id, '')
		 )`, tokenID, campaignID,
	)
	if err != nil {
		return 0, err
	}
	n, err := res.RowsAffected()
	return int(n), err
}

// TokenHasFailedFile reports whether some file of the token failed for good and
// is not being tried again.
func TokenHasFailedFile(database *sql.DB, tokenID string) (bool, error) {
	var failed bool
	err := database.QueryRow(`
		SELECT EXISTS (
			SELECT 1 FROM jobs j
			WHERE j.token_id = ? AND j.state = 'FAILED'
			  AND NOT EXISTS (
			    SELECT 1 FROM jobs o
			    WHERE o.token_id = j.token_id AND COALESCE(o.asset_id, '') = COALESCE(j.asset_id, '') AND o.state != 'FAILED'
			  )
		)`, tokenID,
	).Scan(&failed)
	return failed, err
}

func UpdateJobProgress(database *sql.DB, id string, progress int) error {
	_, err := database.Exec(`UPDATE jobs SET progress = ? WHERE id = ?`, progress, id)
	return err
}

func SetJobResult(database *sql.DB, id, resultJSON string) error {
	_, err := database.Exec(`UPDATE jobs SET result_data = ? WHERE id = ?`, resultJSON, id)
	return err
}

func GetJob(database *sql.DB, id string) (*model.Job, error) {
	j := &model.Job{}
	var createdAt SQLiteTime
	var startedAt, completedAt sql.NullString
	err := database.QueryRow(`
		SELECT id, job_type, campaign_id, token_id, COALESCE(asset_id, ''), state, progress,
		       COALESCE(error_message, ''), COALESCE(input_path, ''), COALESCE(result_data, ''),
		       retry_count, max_retries, created_at, started_at, completed_at
		FROM jobs WHERE id = ?`, id,
	).Scan(
		&j.ID, &j.JobType, &j.CampaignID, &j.TokenID, &j.AssetID,
		&j.State, &j.Progress, &j.ErrorMessage,
		&j.InputPath, &j.ResultData,
		&j.RetryCount, &j.MaxRetries,
		&createdAt, &startedAt, &completedAt,
	)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	j.CreatedAt = createdAt.Time
	if startedAt.Valid {
		var st SQLiteTime
		st.Scan(startedAt.String)
		j.StartedAt = &st.Time
	}
	if completedAt.Valid {
		var ct SQLiteTime
		ct.Scan(completedAt.String)
		j.CompletedAt = &ct.Time
	}
	return j, nil
}

func CountJobsByCampaign(database *sql.DB, campaignID string) (total, completed, failed int, err error) {
	err = database.QueryRow(`
		SELECT
		  COUNT(*),
		  SUM(CASE WHEN state = 'COMPLETED' THEN 1 ELSE 0 END),
		  SUM(CASE WHEN state = 'FAILED' THEN 1 ELSE 0 END)
		FROM jobs WHERE campaign_id = ?`, campaignID,
	).Scan(&total, &completed, &failed)
	return
}

// CountJobsByCampaignDetailed returns counts for each job state within a campaign.
func CountJobsByCampaignDetailed(database *sql.DB, campaignID string) (total, completed, failed, pending, running int, err error) {
	err = database.QueryRow(`
		SELECT
		  COUNT(*),
		  SUM(CASE WHEN state = 'COMPLETED' THEN 1 ELSE 0 END),
		  SUM(CASE WHEN state = 'FAILED' THEN 1 ELSE 0 END),
		  SUM(CASE WHEN state = 'PENDING' THEN 1 ELSE 0 END),
		  SUM(CASE WHEN state = 'RUNNING' THEN 1 ELSE 0 END)
		FROM jobs WHERE campaign_id = ?`, campaignID,
	).Scan(&total, &completed, &failed, &pending, &running)
	return
}

func ListJobsByCampaign(database *sql.DB, campaignID string) ([]model.Job, error) {
	rows, err := database.Query(`
		SELECT id, job_type, campaign_id, token_id, COALESCE(asset_id, ''), state, progress,
		       COALESCE(error_message, ''), retry_count, max_retries, created_at
		FROM jobs WHERE campaign_id = ?
		ORDER BY created_at ASC`, campaignID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var jobs []model.Job
	for rows.Next() {
		var j model.Job
		var createdAt SQLiteTime
		if err := rows.Scan(&j.ID, &j.JobType, &j.CampaignID, &j.TokenID, &j.AssetID,
			&j.State, &j.Progress, &j.ErrorMessage,
			&j.RetryCount, &j.MaxRetries, &createdAt); err != nil {
			return nil, err
		}
		j.CreatedAt = createdAt.Time
		jobs = append(jobs, j)
	}
	return jobs, rows.Err()
}

// EnqueueJobIfNotExists creates a watermark job for one file of a token unless
// one is already waiting or running, or the file is done and the token is only
// waiting for its other files. A finished file is made again when nothing is in
// progress: then the token should have been active, and this repairs it.
// Returns true if no new row was inserted.
func EnqueueJobIfNotExists(database *sql.DB, j *model.Job) (alreadyExists bool, err error) {
	res, err := database.Exec(
		`INSERT INTO jobs (id, job_type, campaign_id, token_id, asset_id, state)
		 SELECT ?, ?, ?, ?, ?, 'PENDING'
		 WHERE NOT EXISTS (
		   SELECT 1 FROM jobs WHERE token_id = ? AND asset_id = ? AND state IN ('PENDING', 'RUNNING')
		 ) AND NOT (
		   EXISTS (SELECT 1 FROM jobs WHERE token_id = ? AND asset_id = ? AND state = 'COMPLETED')
		   AND EXISTS (SELECT 1 FROM jobs WHERE token_id = ? AND state IN ('PENDING', 'RUNNING'))
		 )`,
		j.ID, j.JobType, j.CampaignID, j.TokenID, j.AssetID, j.TokenID, j.AssetID,
		j.TokenID, j.AssetID, j.TokenID,
	)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n == 0, nil
}

// GetJobByToken returns the latest job for a given token ID.
func GetJobByToken(database *sql.DB, tokenID string) (*model.Job, error) {
	j := &model.Job{}
	var createdAt SQLiteTime
	err := database.QueryRow(`
		SELECT id, job_type, campaign_id, token_id, COALESCE(asset_id, ''), state, progress,
		       COALESCE(error_message, ''), retry_count, max_retries, created_at
		FROM jobs WHERE token_id = ?
		ORDER BY created_at DESC LIMIT 1`, tokenID,
	).Scan(&j.ID, &j.JobType, &j.CampaignID, &j.TokenID, &j.AssetID,
		&j.State, &j.Progress, &j.ErrorMessage,
		&j.RetryCount, &j.MaxRetries, &createdAt)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	j.CreatedAt = createdAt.Time
	return j, nil
}

// RequeueInterruptedJobs puts jobs that a previous process left RUNNING back in
// the queue, without counting a retry. Call it once, before any worker starts:
// at that moment nothing can really be running. A running job must never be
// requeued on its age, because a long film legitimately takes hours and a
// second worker would then write the same output file.
func RequeueInterruptedJobs(database *sql.DB) (int, error) {
	res, err := database.Exec(
		`UPDATE jobs SET state = 'PENDING', started_at = NULL, progress = 0, next_retry_at = NULL
		 WHERE state = 'RUNNING'`)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	return int(n), nil
}

// TokenAssetsReady reports whether every file of the token's campaign has a
// completed watermark job. It looks at files, not jobs: a file that failed and
// was then done again has two jobs, and one completed job is enough.
func TokenAssetsReady(database *sql.DB, tokenID string) (bool, error) {
	var missing int
	err := database.QueryRow(`
		SELECT COUNT(*) FROM (
			SELECT asset_id FROM jobs
			WHERE token_id = ? AND asset_id IS NOT NULL AND asset_id != ''
			GROUP BY asset_id
			HAVING SUM(CASE WHEN state = 'COMPLETED' THEN 1 ELSE 0 END) = 0
		)`, tokenID,
	).Scan(&missing)
	return missing == 0, err
}

func InsertWatermarkIndex(database *sql.DB, payloadHex, tokenID, campaignID, recipientID, wmAlgorithm string) error {
	_, err := database.Exec(
		`INSERT OR IGNORE INTO watermark_index (payload_hex, token_id, campaign_id, recipient_id, wm_algorithm) VALUES (?, ?, ?, ?, ?)`,
		payloadHex, tokenID, campaignID, recipientID, wmAlgorithm,
	)
	return err
}

// LookupWatermarkIndex finds a watermark_index row by matching the token_id_hex
// portion of the payload (bytes 2-9 of the 16-byte payload = chars 4-19 of hex).
func LookupWatermarkIndex(database *sql.DB, tokenIDHex string) (tokenID, campaignID, recipientID string, err error) {
	err = database.QueryRow(`
		SELECT token_id, campaign_id, recipient_id
		FROM watermark_index
		WHERE SUBSTR(payload_hex, 5, 16) = ?
		LIMIT 1`, tokenIDHex,
	).Scan(&tokenID, &campaignID, &recipientID)
	if err == sql.ErrNoRows {
		return "", "", "", nil
	}
	return
}

// LookupWatermarkIndexFuzzy finds the best-matching watermark_index row by
// comparing the token_id_hex portion of all stored payloads. Returns the match
// with the smallest hex-character difference count, provided it's within
// maxDiffChars (hex character differences).
func LookupWatermarkIndexFuzzy(database *sql.DB, tokenIDHex string, maxDiffChars int) (tokenID, campaignID, recipientID string, diffCount int, err error) {
	rows, err := database.Query(`
		SELECT payload_hex, token_id, campaign_id, recipient_id
		FROM watermark_index`)
	if err != nil {
		return "", "", "", 0, err
	}
	defer rows.Close()

	bestDiff := maxDiffChars + 1
	for rows.Next() {
		var payloadHex, tID, cID, rID string
		if err := rows.Scan(&payloadHex, &tID, &cID, &rID); err != nil {
			continue
		}
		// Extract token_id_hex portion (chars 4-19, 0-indexed)
		if len(payloadHex) < 20 {
			continue
		}
		storedTokenHex := payloadHex[4:20]
		diff := hexCharDiff(storedTokenHex, tokenIDHex)
		if diff < bestDiff {
			bestDiff = diff
			tokenID = tID
			campaignID = cID
			recipientID = rID
			diffCount = diff
		}
	}
	if bestDiff > maxDiffChars {
		return "", "", "", 0, nil
	}
	return tokenID, campaignID, recipientID, diffCount, nil
}

// hexCharDiff counts the number of differing hex characters between two
// equal-length hex strings. Returns len(a)+1 if lengths differ.
func hexCharDiff(a, b string) int {
	if len(a) != len(b) {
		return len(a) + 1
	}
	diff := 0
	for i := range a {
		if a[i] != b[i] {
			diff++
		}
	}
	return diff
}
