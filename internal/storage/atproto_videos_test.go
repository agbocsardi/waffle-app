package storage_test

import (
	"database/sql"
	"errors"
	"testing"
	"time"

	"waffle-app/internal/storage"
)

// seedATPConversation creates an account, a conversation and its members.
func seedATPConversation(t *testing.T, db *storage.DB, members ...string) string {
	t.Helper()

	const convID = "conv-1"
	const spaceURI = "at://did:plc:alice/space/app.waffle.conversation/abc"

	if _, err := db.Exec(
		`INSERT INTO atp_accounts (did, handle, pds_url, access_jwt_enc, refresh_jwt_enc)
		 VALUES (?, ?, ?, ?, ?)`,
		"did:plc:alice", "alice.test", "https://pds.test", []byte("a"), []byte("r"),
	); err != nil {
		t.Fatalf("insert account: %v", err)
	}
	if _, err := db.Exec(
		`INSERT INTO atp_conversations (id, space_uri, owner_did, title, invite_code)
		 VALUES (?, ?, ?, ?, ?)`,
		convID, spaceURI, "did:plc:alice", "Family", "invite-code",
	); err != nil {
		t.Fatalf("insert conversation: %v", err)
	}
	for _, did := range members {
		if _, err := db.Exec(
			`INSERT INTO atp_members (conversation_id, did, handle) VALUES (?, ?, ?)`,
			convID, did, did[len("did:plc:"):]+".test",
		); err != nil {
			t.Fatalf("insert member %s: %v", did, err)
		}
	}
	return convID
}

func TestATPVideoUpsertAndLookup(t *testing.T) {
	db := newTestDB(t)
	convID := seedATPConversation(t, db, "did:plc:alice", "did:plc:bob")

	first := time.Now().UTC().Add(-2 * time.Hour).Truncate(time.Second)
	second := first.Add(time.Hour)

	aliceVideo := storage.ATPVideo{
		ID:             "video-alice",
		ConversationID: convID,
		AuthorDID:      "did:plc:alice",
		RKey:           "3abc",
		RecordCID:      "bafyrecord1",
		VideoCID:       "bafyvideo1",
		VideoSize:      1024,
		PosterCID:      "bafyposter1",
		PosterSize:     512,
		CreatedAt:      first,
	}
	if err := db.UpsertATPVideo(aliceVideo); err != nil {
		t.Fatalf("UpsertATPVideo: %v", err)
	}

	// A rediscovered record replaces the indexed blob refs instead of failing.
	updated := aliceVideo
	updated.VideoCID = "bafyvideo1b"
	updated.VideoSize = 2048
	updated.PosterCID = ""
	updated.PosterSize = 0
	if err := db.UpsertATPVideo(updated); err != nil {
		t.Fatalf("UpsertATPVideo (update): %v", err)
	}

	got, err := db.GetATPVideo("video-alice")
	if err != nil {
		t.Fatalf("GetATPVideo: %v", err)
	}
	if got.VideoCID != "bafyvideo1b" || got.VideoSize != 2048 {
		t.Fatalf("video ref not updated: %+v", got)
	}
	if got.PosterCID != "" || got.PosterSize != 0 {
		t.Fatalf("poster ref not cleared: %+v", got)
	}
	if got.AuthorHandle != "alice.test" {
		t.Fatalf("AuthorHandle = %q, want alice.test", got.AuthorHandle)
	}
	if got.RecordCID != "bafyrecord1" || got.RKey != "3abc" {
		t.Fatalf("record identity lost: %+v", got)
	}
	if !got.CreatedAt.Equal(first) {
		t.Fatalf("CreatedAt = %v, want %v", got.CreatedAt, first)
	}

	if _, err := db.GetATPVideo("missing"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("GetATPVideo(missing) = %v, want sql.ErrNoRows", err)
	}

	bobVideo := storage.ATPVideo{
		ID:             "video-bob",
		ConversationID: convID,
		AuthorDID:      "did:plc:bob",
		RKey:           "3def",
		RecordCID:      "bafyrecord2",
		VideoCID:       "bafyvideo2",
		VideoSize:      4096,
		CreatedAt:      second,
	}
	if err := db.UpsertATPVideo(bobVideo); err != nil {
		t.Fatalf("UpsertATPVideo (bob): %v", err)
	}

	videos, err := db.ListATPVideos(convID)
	if err != nil {
		t.Fatalf("ListATPVideos: %v", err)
	}
	if len(videos) != 2 {
		t.Fatalf("videos = %d, want 2", len(videos))
	}
	if videos[0].ID != "video-bob" || videos[1].ID != "video-alice" {
		t.Fatalf("videos not newest first: %+v", videos)
	}
	if videos[1].PosterCID != "" {
		t.Fatalf("alice poster not nil: %+v", videos[1])
	}
	if videos[0].PosterCID != "" || videos[0].PosterSize != 0 {
		t.Fatalf("bob poster not nil: %+v", videos[0])
	}

	if err := db.DeleteATPVideo("video-alice"); err != nil {
		t.Fatalf("DeleteATPVideo: %v", err)
	}
	if _, err := db.GetATPVideo("video-alice"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("deleted video still present: %v", err)
	}
}

func TestListATPVideosHidesFormerMembers(t *testing.T) {
	db := newTestDB(t)
	convID := seedATPConversation(t, db, "did:plc:alice", "did:plc:bob")

	for _, v := range []storage.ATPVideo{
		{
			ID: "video-alice", ConversationID: convID, AuthorDID: "did:plc:alice", RKey: "a",
			RecordCID: "rec-a", VideoCID: "cid-a", VideoSize: 10, CreatedAt: time.Now().UTC().Add(-time.Hour),
		},
		{
			ID: "video-bob", ConversationID: convID, AuthorDID: "did:plc:bob", RKey: "b",
			RecordCID: "rec-b", VideoCID: "cid-b", VideoSize: 10, CreatedAt: time.Now().UTC(),
		},
	} {
		if err := db.UpsertATPVideo(v); err != nil {
			t.Fatalf("UpsertATPVideo: %v", err)
		}
	}

	if _, err := db.Exec(
		`DELETE FROM atp_members WHERE conversation_id = ? AND did = ?`, convID, "did:plc:bob",
	); err != nil {
		t.Fatalf("remove bob: %v", err)
	}

	videos, err := db.ListATPVideos(convID)
	if err != nil {
		t.Fatalf("ListATPVideos: %v", err)
	}
	if len(videos) != 1 || videos[0].ID != "video-alice" {
		t.Fatalf("former member's videos not hidden: %+v", videos)
	}

	// The row itself stays readable so the media gate can tell an authorization
	// failure apart from a missing video.
	gone, err := db.GetATPVideo("video-bob")
	if err != nil {
		t.Fatalf("GetATPVideo(bob): %v", err)
	}
	if gone.AuthorHandle != "" {
		t.Fatalf("former member handle should be empty, got %q", gone.AuthorHandle)
	}
}

func TestFinalizeATPUploadCommitsBothChanges(t *testing.T) {
	db := newTestDB(t)
	convID := seedATPConversation(t, db, "did:plc:alice")

	job := storage.ATPUploadJob{
		ID:             "3job",
		ConversationID: convID,
		AuthorDID:      "did:plc:alice",
		Status:         "publishing",
		SizeBytes:      2048,
	}
	if err := db.CreateATPUploadJob(job); err != nil {
		t.Fatalf("CreateATPUploadJob: %v", err)
	}

	video := storage.ATPVideo{
		ID:             "video-1",
		ConversationID: convID,
		AuthorDID:      "did:plc:alice",
		RKey:           "3job",
		RecordCID:      "rec-1",
		VideoCID:       "cid-1",
		VideoSize:      2048,
		PosterCID:      "poster-1",
		PosterSize:     256,
		CreatedAt:      time.Now().UTC(),
	}
	if err := db.FinalizeATPUpload(video, job.ID); err != nil {
		t.Fatalf("FinalizeATPUpload: %v", err)
	}

	if _, err := db.GetATPUploadJob(job.ID); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("job survived finalize: %v", err)
	}
	stored, err := db.GetATPVideo("video-1")
	if err != nil {
		t.Fatalf("GetATPVideo after finalize: %v", err)
	}
	if stored.RKey != "3job" || stored.VideoCID != "cid-1" || stored.PosterCID != "poster-1" {
		t.Fatalf("unexpected finalized video %+v", stored)
	}
}

func TestFinalizeATPUploadRollsBackOnFailure(t *testing.T) {
	db := newTestDB(t)
	convID := seedATPConversation(t, db, "did:plc:alice")

	job := storage.ATPUploadJob{
		ID:             "3job",
		ConversationID: convID,
		AuthorDID:      "did:plc:alice",
		Status:         "publishing",
	}
	if err := db.CreateATPUploadJob(job); err != nil {
		t.Fatalf("CreateATPUploadJob: %v", err)
	}

	// A video row for an unknown conversation violates the foreign key, so the
	// whole transaction must roll back and leave the job row in place.
	bad := storage.ATPVideo{
		ID:             "video-bad",
		ConversationID: "missing-conversation",
		AuthorDID:      "did:plc:alice",
		RKey:           "3job",
		RecordCID:      "rec-1",
		VideoCID:       "cid-1",
		VideoSize:      10,
		CreatedAt:      time.Now().UTC(),
	}
	if err := db.FinalizeATPUpload(bad, job.ID); err == nil {
		t.Fatal("FinalizeATPUpload succeeded for a bad row")
	}

	still, err := db.GetATPUploadJob(job.ID)
	if err != nil {
		t.Fatalf("job dropped despite rollback: %v", err)
	}
	if still.Status != "publishing" {
		t.Fatalf("job status = %q, want publishing", still.Status)
	}
	if _, err := db.GetATPVideo("video-bad"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("bad video row committed: %v", err)
	}
}

func TestATPUploadJobLifecycle(t *testing.T) {
	db := newTestDB(t)
	convID := seedATPConversation(t, db, "did:plc:alice", "did:plc:bob")

	if err := db.CreateATPUploadJob(storage.ATPUploadJob{
		ID:             "job-a",
		ConversationID: convID,
		AuthorDID:      "did:plc:alice",
		Status:         "pending",
		SizeBytes:      4096,
	}); err != nil {
		t.Fatalf("CreateATPUploadJob: %v", err)
	}

	job, err := db.GetATPUploadJob("job-a")
	if err != nil {
		t.Fatalf("GetATPUploadJob: %v", err)
	}
	if job.Status != "pending" || job.SizeBytes != 4096 || job.AuthorDID != "did:plc:alice" {
		t.Fatalf("unexpected job %+v", job)
	}
	if job.CreatedAt.IsZero() || job.UpdatedAt.IsZero() {
		t.Fatalf("timestamps not populated: %+v", job)
	}

	if err := db.UpdateATPUploadJobStatus("job-a", "processing"); err != nil {
		t.Fatalf("UpdateATPUploadJobStatus: %v", err)
	}
	job, err = db.GetATPUploadJob("job-a")
	if err != nil {
		t.Fatalf("GetATPUploadJob: %v", err)
	}
	if job.Status != "processing" {
		t.Fatalf("status = %q, want processing", job.Status)
	}

	if _, err := db.GetATPUploadJob("missing"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("GetATPUploadJob(missing) = %v, want sql.ErrNoRows", err)
	}

	if err := db.DeleteATPUploadJob("job-a"); err != nil {
		t.Fatalf("DeleteATPUploadJob: %v", err)
	}
	if _, err := db.GetATPUploadJob("job-a"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("job survived delete: %v", err)
	}
}

func TestListATPUploadJobsFiltersAndOrders(t *testing.T) {
	db := newTestDB(t)
	convID := seedATPConversation(t, db, "did:plc:alice")

	base := time.Now().UTC().Add(-24 * time.Hour).Truncate(time.Second)
	seed := []struct {
		id      string
		author  string
		status  string
		created time.Time
	}{
		{"job-pending", "did:plc:alice", "pending", base},
		{"job-error", "did:plc:alice", "error", base.Add(time.Hour)},
		{"job-done", "did:plc:alice", "ready", base.Add(2 * time.Hour)},
		{"job-former", "did:plc:carol", "pending", base.Add(3 * time.Hour)},
	}
	for _, s := range seed {
		if _, err := db.Exec(
			`INSERT INTO atp_upload_jobs (id, conversation_id, author_did, status, size_bytes, created_at, updated_at)
			 VALUES (?, ?, ?, ?, ?, ?, ?)`,
			s.id, convID, s.author, s.status, 10, s.created, s.created,
		); err != nil {
			t.Fatalf("insert job %s: %v", s.id, err)
		}
	}

	jobs, err := db.ListATPUploadJobs(convID)
	if err != nil {
		t.Fatalf("ListATPUploadJobs: %v", err)
	}
	if len(jobs) != 2 {
		t.Fatalf("jobs = %d (%+v), want 2", len(jobs), jobs)
	}
	if jobs[0].ID != "job-error" || jobs[1].ID != "job-pending" {
		t.Fatalf("jobs not filtered/ordered: %+v", jobs)
	}
}

func TestFailStaleATPUploadJobs(t *testing.T) {
	db := newTestDB(t)
	convID := seedATPConversation(t, db, "did:plc:alice")

	for _, s := range []struct{ id, status string }{
		{"job-1", "pending"},
		{"job-2", "processing"},
		{"job-3", "publishing"},
		{"job-4", "error"},
		{"job-5", "ready"},
	} {
		if _, err := db.Exec(
			`INSERT INTO atp_upload_jobs (id, conversation_id, author_did, status) VALUES (?, ?, ?, ?)`,
			s.id, convID, "did:plc:alice", s.status,
		); err != nil {
			t.Fatalf("insert job %s: %v", s.id, err)
		}
	}

	n, err := db.FailStaleATPUploadJobs()
	if err != nil {
		t.Fatalf("FailStaleATPUploadJobs: %v", err)
	}
	if n != 3 {
		t.Fatalf("marked %d jobs, want 3", n)
	}

	for _, id := range []string{"job-1", "job-2", "job-3"} {
		job, err := db.GetATPUploadJob(id)
		if err != nil {
			t.Fatalf("GetATPUploadJob(%s): %v", id, err)
		}
		if job.Status != "error" {
			t.Fatalf("%s status = %q, want error", id, job.Status)
		}
	}
	done, err := db.GetATPUploadJob("job-5")
	if err != nil {
		t.Fatalf("GetATPUploadJob(job-5): %v", err)
	}
	if done.Status != "ready" {
		t.Fatalf("finished job touched: %+v", done)
	}

	again, err := db.FailStaleATPUploadJobs()
	if err != nil {
		t.Fatalf("FailStaleATPUploadJobs (second run): %v", err)
	}
	if again != 0 {
		t.Fatalf("second run marked %d jobs, want 0", again)
	}
}
