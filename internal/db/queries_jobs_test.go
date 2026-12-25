package db

import (
	"testing"

	"github.com/YannKr/downloadonce/internal/model"
)

func TestTokenAssetsReady(t *testing.T) {
	database := newTestDB(t)
	add := func(id, asset, state string) {
		t.Helper()
		if err := EnqueueJob(database, &model.Job{ID: id, JobType: "watermark_image", CampaignID: "c", TokenID: "tok", AssetID: asset}); err != nil {
			t.Fatal(err)
		}
		if _, err := database.Exec(`UPDATE jobs SET state = ? WHERE id = ?`, state, id); err != nil {
			t.Fatal(err)
		}
	}
	check := func(want bool) {
		t.Helper()
		got, err := TokenAssetsReady(database, "tok")
		if err != nil || got != want {
			t.Fatalf("ready = %v (%v), want %v", got, err, want)
		}
	}
	add("1", "a", "COMPLETED")
	add("2", "b", "FAILED")
	check(false)
	add("3", "b", "RUNNING")
	check(false)
	// The second attempt at b succeeds; its old failed job must not block.
	if err := CompleteJob(database, "3"); err != nil {
		t.Fatal(err)
	}
	check(true)
}

func TestRequeueInterruptedJobs(t *testing.T) {
	database := newTestDB(t)
	for _, id := range []string{"1", "2"} {
		if err := EnqueueJob(database, &model.Job{ID: id, JobType: "watermark_video", CampaignID: "c", TokenID: id}); err != nil {
			t.Fatal(err)
		}
	}
	running, err := ClaimNextJob(database, []string{"watermark_video"})
	if err != nil || running == nil {
		t.Fatalf("claim: %v %v", running, err)
	}
	if n, err := RequeueInterruptedJobs(database); err != nil || n != 1 {
		t.Fatalf("requeued %d (%v), want 1", n, err)
	}
	job, err := GetJob(database, running.ID)
	if err != nil || job.State != "PENDING" || job.RetryCount != 0 {
		t.Fatalf("job = %+v (%v), want PENDING with no retry spent", job, err)
	}
}

func TestRetryFailedJobs(t *testing.T) {
	database := newTestDB(t)
	for _, j := range []struct{ id, token, campaign, asset, state string }{
		{"1", "tok", "c", "a", "COMPLETED"},
		{"2", "tok", "c", "b", "FAILED"},
		{"3", "tok", "c", "b", "FAILED"}, // the same file, failed twice
		{"4", "tok", "c", "d", "FAILED"}, // done since
		{"5", "tok", "c", "d", "COMPLETED"},
		{"6", "other", "c", "b", "FAILED"},
	} {
		if err := EnqueueJob(database, &model.Job{ID: j.id, JobType: "watermark_image", CampaignID: j.campaign, TokenID: j.token, AssetID: j.asset}); err != nil {
			t.Fatal(err)
		}
		if _, err := database.Exec(`UPDATE jobs SET state = ? WHERE id = ?`, j.state, j.id); err != nil {
			t.Fatal(err)
		}
	}
	if failed, err := TokenHasFailedFile(database, "tok"); err != nil || !failed {
		t.Fatalf("failed = %v (%v), want true", failed, err)
	}
	if n, err := RetryFailedJobs(database, "tok", "someone-elses-campaign"); err != nil || n != 0 {
		t.Fatalf("retried %d (%v) through another campaign, want 0", n, err)
	}
	if n, err := RetryFailedJobs(database, "tok", "c"); err != nil || n != 1 {
		t.Fatalf("retried %d (%v), want 1", n, err)
	}
	if failed, err := TokenHasFailedFile(database, "tok"); err != nil || failed {
		t.Fatalf("failed = %v (%v) while a retry is queued, want false", failed, err)
	}
	if other, _ := GetJob(database, "6"); other.State != "FAILED" {
		t.Fatalf("another recipient's job became %s", other.State)
	}
}

func TestEnqueueJobIfNotExistsLeavesFinishedFilesAlone(t *testing.T) {
	database := newTestDB(t)
	job := func(id, asset string) *model.Job {
		return &model.Job{ID: id, JobType: "watermark_video", CampaignID: "c", TokenID: "tok", AssetID: asset}
	}
	for id, asset := range map[string]string{"1": "a", "2": "b"} {
		if err := EnqueueJob(database, job(id, asset)); err != nil {
			t.Fatal(err)
		}
	}
	if err := CompleteJob(database, "1"); err != nil {
		t.Fatal(err)
	}
	for _, asset := range []string{"a", "b"} {
		if exists, err := EnqueueJobIfNotExists(database, job("new-"+asset, asset)); err != nil || !exists {
			t.Fatalf("file %s was queued again (%v) while the token waits for the other file", asset, err)
		}
	}
	// Everything is done, yet the link is still being asked for: make it again.
	if err := CompleteJob(database, "2"); err != nil {
		t.Fatal(err)
	}
	if exists, err := EnqueueJobIfNotExists(database, job("new", "a")); err != nil || exists {
		t.Fatalf("exists = %v (%v), want a new job", exists, err)
	}
}
