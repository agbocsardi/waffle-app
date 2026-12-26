package uploads

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"tangled.org/agbocsardi.com/sippy/core/atproto/spaces"
	"tangled.org/agbocsardi.com/sippy/core/blob"
	"tangled.org/agbocsardi.com/sippy/core/groupkeys"
	"tangled.org/agbocsardi.com/sippy/core/media"
	"tangled.org/agbocsardi.com/sippy/core/waffle"
)

func testRecipient(t *testing.T, did string) (groupkeys.Recipient, *groupkeys.KeyPair) {
	t.Helper()
	kp, err := groupkeys.GenerateKeyPair(time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatalf("GenerateKeyPair: %v", err)
	}
	return groupkeys.Recipient{
		DID:       did,
		KeyID:     kp.KeyID,
		Algorithm: kp.Algorithm,
		PublicKey: kp.PublicKey(),
	}, kp
}

func writeStaging(t *testing.T, initData []byte, segments [][]byte, durations []int64) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "init.mp4"), initData, 0o600); err != nil {
		t.Fatal(err)
	}
	rawDurations, err := json.Marshal(durations)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "durations.json"), rawDurations, 0o600); err != nil {
		t.Fatal(err)
	}
	for i, segment := range segments {
		if err := os.WriteFile(filepath.Join(dir, "seg-"+itoa(i)+".m4s"), segment, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func itoa(i int) string {
	if i == 0 {
		return "0"
	}
	var buf [20]byte
	pos := len(buf)
	for i > 0 {
		pos--
		buf[pos] = byte('0' + i%10)
		i /= 10
	}
	return string(buf[pos:])
}

func blobReceipt(t *testing.T, ref spaces.BlobRef) []byte {
	t.Helper()
	raw, err := json.Marshal(struct {
		Blob spaces.BlobRef `json:"blob"`
	}{Blob: ref})
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestPrepareEncryptedAndFullLifecycle(t *testing.T) {
	dir := t.TempDir()
	q, err := Open(dir)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	conv := "at://did:plc:owner/space/app.sippy.temp.conversation/3k7x2ab3cd4ef"
	author := "did:plc:alice"
	recipient, kp := testRecipient(t, author)
	initPlain := []byte("ftyp+moov-init-data")
	seg0 := []byte("moof+mdat-segment-0")
	seg1 := []byte("moof+mdat-segment-1")
	staging := writeStaging(t, initPlain, [][]byte{seg0, seg1}, []int64{6000, 4000})
	meta := &media.Metadata{
		Language: "en",
		Transcript: []media.TranscriptSegment{
			{StartMs: 0, EndMs: 1200, Text: "hello there"},
		},
	}

	job, err := q.PrepareEncrypted(conv, author, staging, 720, 1280, meta, []groupkeys.Recipient{recipient})
	if err != nil {
		t.Fatalf("PrepareEncrypted: %v", err)
	}
	if job.ID == "" || job.ConversationID != conv || job.AuthorDID != author {
		t.Fatalf("job identity = %+v", job)
	}
	if job.State != StatePending || job.CreatedAtMs <= 0 {
		t.Fatalf("job state/time = %+v", job)
	}
	if len(job.Steps) != 6 {
		t.Fatalf("steps = %d, want init + 2 segments + metadata + envelope + record = 6", len(job.Steps))
	}
	for i := 0; i < len(job.Steps)-1; i++ {
		if job.Steps[i].Kind != StepKindBlob {
			t.Fatalf("step %d kind = %q, want blob", i, job.Steps[i].Kind)
		}
	}
	recordStep := job.Steps[len(job.Steps)-1]
	if recordStep.Kind != StepKindRecord || recordStep.Record == nil {
		t.Fatalf("final step = %+v, want record", recordStep)
	}
	rec := *recordStep.Record
	if recordStep.Space != conv || recordStep.RKey == "" || recordStep.Collection != waffle.CollectionVideo {
		t.Fatalf("record step target = %+v", recordStep)
	}
	if err := rec.Validate(); err != nil {
		t.Fatalf("prepared record Validate: %v", err)
	}
	if rec.Media.Key == nil || rec.Media.Key.Envelope.Ref.Link == "" {
		t.Fatalf("prepared record has no key envelope: %+v", rec.Media.Key)
	}
	if rec.AspectRatio == nil || rec.AspectRatio.Width != 720 || rec.AspectRatio.Height != 1280 {
		t.Fatalf("prepared record aspect = %+v", rec.AspectRatio)
	}

	blobs := make(map[string][]byte)
	for _, step := range job.Steps {
		if step.Kind != StepKindBlob {
			continue
		}
		if err := blob.ValidateCID(step.CID); err != nil {
			t.Fatalf("step %q has invalid CID %q: %v", step.MimeType, step.CID, err)
		}
		wantPath := filepath.Join(dir, job.ID, step.CID)
		if step.BodyPath != wantPath {
			t.Fatalf("BodyPath = %q, want %q", step.BodyPath, wantPath)
		}
		data, err := os.ReadFile(wantPath)
		if err != nil {
			t.Fatalf("read staged blob %s: %v", step.CID, err)
		}
		if err := waffle.VerifyBlob(step.ExpectedRef, data); err != nil {
			t.Fatalf("staged blob %s does not match expected ref: %v", step.CID, err)
		}
		blobs[step.CID] = data
	}
	if _, err := os.Stat(filepath.Join(dir, "queue.json")); err != nil {
		t.Fatalf("queue.json was not persisted: %v", err)
	}

	for i := 0; ; i++ {
		if i > len(job.Steps)+2 {
			t.Fatal("upload lifecycle did not finish")
		}
		step, ok, err := q.NextStep(job.ID)
		if err != nil {
			t.Fatalf("NextStep: %v", err)
		}
		if !ok {
			t.Fatal("NextStep returned no step before job completion")
		}
		current, _ := q.Get(job.ID)
		switch step.Kind {
		case StepKindBlob:
			if current.State != StateUploading {
				t.Fatalf("state during blob step = %q, want uploading", current.State)
			}
			done, err := q.CompleteStep(job.ID, 200, blobReceipt(t, step.ExpectedRef))
			if err != nil {
				t.Fatalf("CompleteStep blob %d: %v", i, err)
			}
			if done {
				t.Fatalf("CompleteStep marked job done after blob step %d", i)
			}
		case StepKindRecord:
			if current.State != StatePublishing {
				t.Fatalf("state during record step = %q, want publishing", current.State)
			}
			done, err := q.CompleteStep(job.ID, 200, []byte(`{"uri":"at://x/space","cid":"cid-1"}`))
			if err != nil {
				t.Fatalf("CompleteStep record: %v", err)
			}
			if !done {
				t.Fatal("CompleteStep record did not report done")
			}
			goto finished
		default:
			t.Fatalf("unknown step kind %q", step.Kind)
		}
	}
finished:
	doneJob, ok := q.Get(job.ID)
	if !ok || doneJob.State != StateDone {
		t.Fatalf("finished job = %+v, ok=%v", doneJob, ok)
	}
	if got := q.Pending(); len(got) != 0 {
		t.Fatalf("Pending after completion = %+v, want empty", got)
	}
	step, ok, err := q.NextStep(job.ID)
	if err != nil || ok || step.Kind != "" {
		t.Fatalf("NextStep after done = (%+v, %v, %v), want zero,false,nil", step, ok, err)
	}
	if _, err := os.Stat(filepath.Join(dir, job.ID)); !os.IsNotExist(err) {
		t.Fatalf("completed job directory still exists: %v", err)
	}

	envBytes := blobs[rec.Media.Key.Envelope.Ref.Link]
	cek, err := groupkeys.UnwrapCEK(groupkeys.WrapContext{
		SpaceURI:  conv,
		AuthorDID: author,
		RKey:      recordStep.RKey,
	}, author, []*groupkeys.KeyPair{kp}, envBytes)
	if err != nil {
		t.Fatalf("UnwrapCEK: %v", err)
	}
	if got, err := rec.OpenPart(cek, -1, blobs[rec.Media.Init.Ref.Link]); err != nil || !bytes.Equal(got, initPlain) {
		t.Fatalf("OpenPart init = %q, err=%v", got, err)
	}
	for i, want := range [][]byte{seg0, seg1} {
		got, err := rec.OpenPart(cek, i, blobs[rec.Media.Segments[i].Blob.Ref.Link])
		if err != nil || !bytes.Equal(got, want) {
			t.Fatalf("OpenPart segment %d = %q, err=%v", i, got, err)
		}
	}
	gotMeta, err := rec.OpenMetadata(cek, blobs[rec.Media.Metadata.Ref.Link])
	if err != nil {
		t.Fatalf("OpenMetadata: %v", err)
	}
	if gotMeta.FormatReplySnippet(500) != `0:00 re:"hello there"` {
		t.Fatalf("metadata snippet = %q", gotMeta.FormatReplySnippet(500))
	}
}

func TestQueuePersistenceResumesMidUpload(t *testing.T) {
	dir := t.TempDir()
	q, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	conv := "at://did:plc:owner/space/app.sippy.temp.conversation/resume"
	recipient, _ := testRecipient(t, "did:plc:alice")
	staging := writeStaging(t, []byte("init"), [][]byte{[]byte("seg0")}, []int64{5000})
	job, err := q.PrepareEncrypted(conv, "did:plc:alice", staging, 0, 0, nil, []groupkeys.Recipient{recipient})
	if err != nil {
		t.Fatal(err)
	}

	first, ok, err := q.NextStep(job.ID)
	if err != nil || !ok {
		t.Fatalf("first NextStep = (%+v, %v, %v)", first, ok, err)
	}
	done, err := q.CompleteStep(job.ID, 200, blobReceipt(t, first.ExpectedRef))
	if err != nil || done {
		t.Fatalf("complete first = (%v, %v)", done, err)
	}
	remaining, ok, err := q.NextStep(job.ID)
	if err != nil || !ok || remaining.Kind != StepKindBlob {
		t.Fatalf("remaining NextStep = (%+v, %v, %v)", remaining, ok, err)
	}
	if remaining.ExpectedRef == first.ExpectedRef {
		t.Fatal("NextStep did not move past the completed step")
	}
	if _, err := os.Stat(remaining.BodyPath); err != nil {
		t.Fatalf("remaining staged blob missing: %v", err)
	}

	// Simulate process restart: a fresh Queue opens the same directory.
	q2, err := Open(dir)
	if err != nil {
		t.Fatalf("reopen Queue: %v", err)
	}
	reloaded, ok := q2.Get(job.ID)
	if !ok {
		t.Fatal("reopened queue lost the job")
	}
	if reloaded.State != StateUploading {
		t.Fatalf("reloaded state = %q, want uploading", reloaded.State)
	}
	if !reloaded.Steps[0].Done || reloaded.Steps[1].Done {
		t.Fatalf("reloaded progress = %+v", reloaded.Steps)
	}
	resumed, ok, err := q2.NextStep(job.ID)
	if err != nil || !ok {
		t.Fatalf("resumed NextStep = (%+v, %v, %v)", resumed, ok, err)
	}
	if resumed.CID != remaining.CID || resumed.ExpectedRef != remaining.ExpectedRef {
		t.Fatalf("resumed step = %+v, want %+v", resumed, remaining)
	}
	for {
		if resumed.Kind == StepKindRecord {
			done, err := q2.CompleteStep(job.ID, 200, []byte(`{"uri":"u","cid":"c"}`))
			if err != nil || !done {
				t.Fatalf("finish record = (%v, %v)", done, err)
			}
			break
		}
		done, err := q2.CompleteStep(job.ID, 200, blobReceipt(t, resumed.ExpectedRef))
		if err != nil || done {
			t.Fatalf("finish blob = (%v, %v)", done, err)
		}
		resumed, ok, err = q2.NextStep(job.ID)
		if err != nil || !ok {
			t.Fatalf("next resumed step = (%+v, %v, %v)", resumed, ok, err)
		}
	}
	if got, _ := q2.Get(job.ID); got.State != StateDone {
		t.Fatalf("reloaded job state = %q, want done", got.State)
	}

	// A corrupt queue file opens empty rather than failing.
	corruptDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(corruptDir, "queue.json"), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	empty, err := Open(corruptDir)
	if err != nil {
		t.Fatalf("Open corrupt queue: %v", err)
	}
	if got := empty.Pending(); len(got) != 0 {
		t.Fatalf("corrupt queue Pending = %+v, want empty", got)
	}
}

func TestPrepareEncryptedRejectsUnsafeStagingAndInputs(t *testing.T) {
	dir := t.TempDir()
	q, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	recipient, _ := testRecipient(t, "did:plc:alice")
	conv := "at://did:plc:owner/space/app.sippy.temp.conversation/unsafe"
	author := "did:plc:alice"

	valid := func(t *testing.T) string {
		t.Helper()
		return writeStaging(t, []byte("init"), [][]byte{[]byte("seg0")}, []int64{5000})
	}

	t.Run("symlink init", func(t *testing.T) {
		staging := valid(t)
		outside := filepath.Join(t.TempDir(), "secret")
		if err := os.WriteFile(outside, []byte("secret"), 0o600); err != nil {
			t.Fatal(err)
		}
		_ = os.Remove(filepath.Join(staging, "init.mp4"))
		if err := os.Symlink(outside, filepath.Join(staging, "init.mp4")); err != nil {
			t.Fatal(err)
		}
		if _, err := q.PrepareEncrypted(conv, author, staging, 0, 0, nil, []groupkeys.Recipient{recipient}); err == nil {
			t.Fatal("PrepareEncrypted accepted symlinked init.mp4")
		}
	})

	t.Run("symlink segment", func(t *testing.T) {
		staging := valid(t)
		outside := filepath.Join(t.TempDir(), "secret")
		if err := os.WriteFile(outside, []byte("secret"), 0o600); err != nil {
			t.Fatal(err)
		}
		_ = os.Remove(filepath.Join(staging, "seg-0.m4s"))
		if err := os.Symlink(outside, filepath.Join(staging, "seg-0.m4s")); err != nil {
			t.Fatal(err)
		}
		if _, err := q.PrepareEncrypted(conv, author, staging, 0, 0, nil, []groupkeys.Recipient{recipient}); err == nil {
			t.Fatal("PrepareEncrypted accepted symlinked segment")
		}
	})

	t.Run("oversized init", func(t *testing.T) {
		staging := valid(t)
		if err := os.WriteFile(filepath.Join(staging, "init.mp4"), bytes.Repeat([]byte("a"), 200001), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := q.PrepareEncrypted(conv, author, staging, 0, 0, nil, []groupkeys.Recipient{recipient}); err == nil {
			t.Fatal("PrepareEncrypted accepted oversized init.mp4")
		}
	})

	t.Run("oversized durations file", func(t *testing.T) {
		staging := valid(t)
		if err := os.WriteFile(filepath.Join(staging, "durations.json"), bytes.Repeat([]byte(" "), 64*1024+1), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := q.PrepareEncrypted(conv, author, staging, 0, 0, nil, []groupkeys.Recipient{recipient}); err == nil {
			t.Fatal("PrepareEncrypted accepted oversized durations.json")
		}
	})

	t.Run("empty durations", func(t *testing.T) {
		staging := valid(t)
		if err := os.WriteFile(filepath.Join(staging, "durations.json"), []byte("[]"), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := q.PrepareEncrypted(conv, author, staging, 0, 0, nil, []groupkeys.Recipient{recipient}); err == nil {
			t.Fatal("PrepareEncrypted accepted zero segments")
		}
	})

	t.Run("too many durations", func(t *testing.T) {
		staging := valid(t)
		durations := make([]int64, 1001)
		for i := range durations {
			durations[i] = 1000
		}
		raw, _ := json.Marshal(durations)
		if err := os.WriteFile(filepath.Join(staging, "durations.json"), raw, 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := q.PrepareEncrypted(conv, author, staging, 0, 0, nil, []groupkeys.Recipient{recipient}); err == nil {
			t.Fatal("PrepareEncrypted accepted 1001 segments")
		}
	})

	t.Run("oversized segment", func(t *testing.T) {
		staging := valid(t)
		if err := os.WriteFile(filepath.Join(staging, "seg-0.m4s"), bytes.Repeat([]byte("s"), 5_000_001), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := q.PrepareEncrypted(conv, author, staging, 0, 0, nil, []groupkeys.Recipient{recipient}); err == nil {
			t.Fatal("PrepareEncrypted accepted oversized segment")
		}
	})

	t.Run("missing segment", func(t *testing.T) {
		staging := valid(t)
		if err := os.Remove(filepath.Join(staging, "seg-0.m4s")); err != nil {
			t.Fatal(err)
		}
		if _, err := q.PrepareEncrypted(conv, author, staging, 0, 0, nil, []groupkeys.Recipient{recipient}); err == nil {
			t.Fatal("PrepareEncrypted accepted missing segment")
		}
	})

	t.Run("invalid conversation", func(t *testing.T) {
		staging := valid(t)
		if _, err := q.PrepareEncrypted("not-a-space", author, staging, 0, 0, nil, []groupkeys.Recipient{recipient}); err == nil {
			t.Fatal("PrepareEncrypted accepted an invalid conversation URI")
		}
	})

	t.Run("invalid author", func(t *testing.T) {
		staging := valid(t)
		if _, err := q.PrepareEncrypted(conv, "alice", staging, 0, 0, nil, []groupkeys.Recipient{recipient}); err == nil {
			t.Fatal("PrepareEncrypted accepted an invalid author DID")
		}
	})

	t.Run("no recipients", func(t *testing.T) {
		staging := valid(t)
		if _, err := q.PrepareEncrypted(conv, author, staging, 0, 0, nil, nil); err == nil {
			t.Fatal("PrepareEncrypted accepted no recipients")
		}
	})

	if got := q.Pending(); len(got) != 0 {
		t.Fatalf("failed preparations left pending jobs: %+v", got)
	}
}

func TestCompleteStepReceiptMismatchDoesNotAdvance(t *testing.T) {
	dir := t.TempDir()
	q, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	conv := "at://did:plc:owner/space/app.sippy.temp.conversation/receipt"
	recipient, _ := testRecipient(t, "did:plc:alice")
	staging := writeStaging(t, []byte("init"), [][]byte{[]byte("seg0")}, []int64{5000})
	job, err := q.PrepareEncrypted(conv, "did:plc:alice", staging, 0, 0, nil, []groupkeys.Recipient{recipient})
	if err != nil {
		t.Fatal(err)
	}
	step, ok, err := q.NextStep(job.ID)
	if err != nil || !ok || step.Kind != StepKindBlob {
		t.Fatalf("NextStep = (%+v, %v, %v)", step, ok, err)
	}

	mismatches := []spaces.BlobRef{}
	changedCID := step.ExpectedRef
	changedCID.Ref.Link = strings.Repeat("b", len(changedCID.Ref.Link))
	mismatches = append(mismatches, changedCID)
	changedSize := step.ExpectedRef
	changedSize.Size++
	mismatches = append(mismatches, changedSize)
	changedMime := step.ExpectedRef
	changedMime.MimeType = "text/plain"
	mismatches = append(mismatches, changedMime)
	changedType := step.ExpectedRef
	changedType.Type = "not-blob"
	mismatches = append(mismatches, changedType)

	for i, bad := range mismatches {
		done, err := q.CompleteStep(job.ID, 200, blobReceipt(t, bad))
		if err == nil {
			t.Fatalf("mismatch %d was accepted", i)
		}
		if done {
			t.Fatalf("mismatch %d marked job done", i)
		}
		got, _ := q.Get(job.ID)
		if got.State != StateFailed || got.LastError == "" {
			t.Fatalf("mismatch %d state=%q lastError=%q, want failed with error", i, got.State, got.LastError)
		}
		if err := q.Retry(job.ID); err != nil {
			t.Fatalf("Retry after mismatch %d: %v", i, err)
		}
		again, ok, err := q.NextStep(job.ID)
		if err != nil || !ok {
			t.Fatalf("NextStep after mismatch %d = (%+v, %v, %v)", i, again, ok, err)
		}
		if again.ExpectedRef != step.ExpectedRef {
			t.Fatalf("mismatch %d advanced the step", i)
		}
	}
	if done, err := q.CompleteStep(job.ID, 200, []byte("not json")); err == nil || done {
		t.Fatalf("malformed receipt = (%v, %v), want error", done, err)
	}
	if got, _ := q.Get(job.ID); got.State != StateFailed || got.LastError == "" {
		t.Fatalf("malformed receipt state=%q lastError=%q, want failed", got.State, got.LastError)
	}
	if err := q.Retry(job.ID); err != nil {
		t.Fatalf("Retry after malformed receipt: %v", err)
	}
	again, ok, err := q.NextStep(job.ID)
	if err != nil || !ok || again.ExpectedRef != step.ExpectedRef {
		t.Fatalf("malformed receipt advanced step: %+v, %v, %v", again, ok, err)
	}

	done, err := q.CompleteStep(job.ID, 200, blobReceipt(t, step.ExpectedRef))
	if err != nil || done {
		t.Fatalf("correct receipt = (%v, %v)", done, err)
	}
	next, ok, err := q.NextStep(job.ID)
	if err != nil || !ok {
		t.Fatalf("NextStep after correct receipt = (%+v, %v, %v)", next, ok, err)
	}
	if next.ExpectedRef == step.ExpectedRef {
		t.Fatal("correct receipt did not advance the step")
	}
}

func TestCompleteStepNonceTransientAndPermanentErrors(t *testing.T) {
	dir := t.TempDir()
	q, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	conv := "at://did:plc:owner/space/app.sippy.temp.conversation/retry"
	recipient, _ := testRecipient(t, "did:plc:alice")
	staging := writeStaging(t, []byte("init"), [][]byte{[]byte("seg0")}, []int64{5000})
	job, err := q.PrepareEncrypted(conv, "did:plc:alice", staging, 0, 0, nil, []groupkeys.Recipient{recipient})
	if err != nil {
		t.Fatal(err)
	}
	step, ok, err := q.NextStep(job.ID)
	if err != nil || !ok || step.Kind != StepKindBlob {
		t.Fatalf("NextStep = (%+v, %v, %v)", step, ok, err)
	}

	checkSameStep := func(label string) {
		t.Helper()
		again, ok, err := q.NextStep(job.ID)
		if err != nil || !ok {
			t.Fatalf("%s: NextStep = (%+v, %v, %v)", label, again, ok, err)
		}
		if again.ExpectedRef != step.ExpectedRef || again.Kind != step.Kind {
			t.Fatalf("%s: step advanced to %+v", label, again)
		}
	}

	// DPoP nonce challenges: retryable, no step advance.
	for _, tc := range []struct {
		name   string
		status int
		body   string
	}{
		{"401 nonce", 401, `{"error":"use_dpop_nonce"}`},
		{"400 nonce", 400, `{"error":"use_dpop_nonce"}`},
	} {
		done, err := q.CompleteStep(job.ID, tc.status, []byte(tc.body))
		if done || !errors.Is(err, ErrNonceRetry) {
			t.Fatalf("%s: CompleteStep = (%v, %v), want ErrNonceRetry", tc.name, done, err)
		}
		if errors.Is(err, ErrRetryable) {
			t.Fatalf("%s: nonce retry also matched ErrRetryable", tc.name)
		}
		if got, _ := q.Get(job.ID); got.State == StateFailed {
			t.Fatalf("%s: job was marked failed", tc.name)
		}
		checkSameStep(tc.name)
	}

	// Transient failures: retryable, LastError recorded, no step advance.
	for _, status := range []int{500, 503, 429, 408} {
		done, err := q.CompleteStep(job.ID, status, []byte(`{"error":"oops"}`))
		if done || !errors.Is(err, ErrRetryable) {
			t.Fatalf("status %d: CompleteStep = (%v, %v), want ErrRetryable", status, done, err)
		}
		got, _ := q.Get(job.ID)
		if got.LastError == "" {
			t.Fatalf("status %d: LastError was not recorded", status)
		}
		if got.State == StateFailed {
			t.Fatalf("status %d: transient failure marked job failed", status)
		}
		checkSameStep("transient")
	}

	done, err := q.CompleteStep(job.ID, 200, blobReceipt(t, step.ExpectedRef))
	if err != nil || done {
		t.Fatalf("success after retries = (%v, %v)", done, err)
	}
	if got, _ := q.Get(job.ID); got.LastError != "" {
		t.Fatalf("LastError was not cleared on success: %q", got.LastError)
	}

	// A permanent 4xx fails the job and records LastError without advancing.
	job2, err := q.PrepareEncrypted(conv, "did:plc:alice", staging, 0, 0, nil, []groupkeys.Recipient{recipient})
	if err != nil {
		t.Fatal(err)
	}
	step2, ok, err := q.NextStep(job2.ID)
	if err != nil || !ok {
		t.Fatalf("job2 NextStep = (%+v, %v, %v)", step2, ok, err)
	}
	done, err = q.CompleteStep(job2.ID, 400, []byte(`{"error":"InvalidRequest"}`))
	if done || err == nil {
		t.Fatalf("permanent 400 = (%v, %v), want error", done, err)
	}
	if errors.Is(err, ErrRetryable) || errors.Is(err, ErrNonceRetry) {
		t.Fatalf("permanent 400 was classified retryable: %v", err)
	}
	got2, _ := q.Get(job2.ID)
	if got2.State != StateFailed || got2.LastError == "" {
		t.Fatalf("job2 after permanent error = %+v", got2)
	}
	if got2.Steps[0].Done {
		t.Fatal("permanent error marked step done")
	}
}

func TestCancelRemovesJobAndStagedFiles(t *testing.T) {
	dir := t.TempDir()
	q, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	conv := "at://did:plc:owner/space/app.sippy.temp.conversation/cancel"
	recipient, _ := testRecipient(t, "did:plc:alice")
	staging := writeStaging(t, []byte("init"), [][]byte{[]byte("seg0")}, []int64{5000})
	job, err := q.PrepareEncrypted(conv, "did:plc:alice", staging, 0, 0, nil, []groupkeys.Recipient{recipient})
	if err != nil {
		t.Fatal(err)
	}
	other, err := q.PrepareEncrypted(conv, "did:plc:alice", staging, 0, 0, nil, []groupkeys.Recipient{recipient})
	if err != nil {
		t.Fatal(err)
	}
	jobDir := filepath.Join(dir, job.ID)
	if _, err := os.Stat(jobDir); err != nil {
		t.Fatalf("job directory missing before cancel: %v", err)
	}
	if err := q.Cancel(job.ID); err != nil {
		t.Fatalf("Cancel: %v", err)
	}
	if _, ok := q.Get(job.ID); ok {
		t.Fatal("Cancel left the job in the queue")
	}
	if _, err := os.Stat(jobDir); !os.IsNotExist(err) {
		t.Fatalf("Cancel left staged files behind: %v", err)
	}
	pending := q.Pending()
	if len(pending) != 1 || pending[0].ID != other.ID {
		t.Fatalf("Pending after cancel = %+v, want only %s", pending, other.ID)
	}
	reopened, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := reopened.Get(job.ID); ok {
		t.Fatal("Canceled job reappeared after reopen")
	}
	if got, ok := reopened.Get(other.ID); !ok || got.State != StatePending {
		t.Fatalf("other job after reopen = (%+v, %v)", got, ok)
	}
	if err := q.Cancel("missing"); err == nil {
		t.Fatal("Cancel accepted an unknown job ID")
	}
}

func TestCompleteStepAtIdempotentDuplicateAndOutOfOrder(t *testing.T) {
	dir := t.TempDir()
	q, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	conv := "at://did:plc:owner/space/app.sippy.temp.conversation/stepat"
	recipient, _ := testRecipient(t, "did:plc:alice")
	staging := writeStaging(t, []byte("init"), [][]byte{[]byte("seg0")}, []int64{5000})
	job, err := q.PrepareEncrypted(conv, "did:plc:alice", staging, 0, 0, nil, []groupkeys.Recipient{recipient})
	if err != nil {
		t.Fatal(err)
	}

	step0, ok, err := q.NextStep(job.ID)
	if err != nil || !ok || step0.Index != 0 {
		t.Fatalf("NextStep 0 = (%+v, %v, %v)", step0, ok, err)
	}
	// Out-of-order completion for step 1 before step 0 is rejected without mutating state.
	if done, err := q.CompleteStepAt(job.ID, 1, 200, blobReceipt(t, job.Steps[1].ExpectedRef)); err == nil || done {
		t.Fatalf("out-of-order CompleteStepAt(1) = (%v, %v), want error", done, err)
	}
	// Complete step 0 legitimately.
	if done, err := q.CompleteStepAt(job.ID, 0, 200, blobReceipt(t, step0.ExpectedRef)); err != nil || done {
		t.Fatalf("CompleteStepAt(0) = (%v, %v)", done, err)
	}
	// Duplicate completion for step 0 is ignored idempotently and does NOT advance step 1.
	if done, err := q.CompleteStepAt(job.ID, 0, 200, blobReceipt(t, step0.ExpectedRef)); err != nil || done {
		t.Fatalf("duplicate CompleteStepAt(0) = (%v, %v), want (false, nil)", done, err)
	}
	step1, ok, err := q.NextStep(job.ID)
	if err != nil || !ok || step1.Index != 1 {
		t.Fatalf("NextStep after duplicate 0 = (%+v, %v, %v), want step 1", step1, ok, err)
	}

	// Complete remaining blob steps until the final record step.
	for step1.Kind == StepKindBlob {
		if done, err := q.CompleteStepAt(job.ID, step1.Index, 200, blobReceipt(t, step1.ExpectedRef)); err != nil || done {
			t.Fatalf("CompleteStepAt(%d) = (%v, %v)", step1.Index, done, err)
		}
		step1, ok, err = q.NextStep(job.ID)
		if err != nil || !ok {
			t.Fatalf("NextStep = (%+v, %v, %v)", step1, ok, err)
		}
	}
	if step1.Kind != StepKindRecord {
		t.Fatalf("expected record step, got %+v", step1)
	}
	// A stray uploadBlob 200 body sent to the record step MUST NOT mark the job done.
	if done, err := q.CompleteStepAt(job.ID, step1.Index, 200, blobReceipt(t, job.Steps[0].ExpectedRef)); err == nil || done {
		t.Fatalf("blob receipt on record step = (%v, %v), want error", done, err)
	}
	got, _ := q.Get(job.ID)
	if got.State != StateFailed {
		t.Fatalf("state after bad record receipt = %q, want failed", got.State)
	}
	// Explicit Retry restores publishing state; valid record receipt finishes the job.
	if err := q.Retry(job.ID); err != nil {
		t.Fatalf("Retry: %v", err)
	}
	got, _ = q.Get(job.ID)
	if got.State != StatePublishing || got.LastError != "" {
		t.Fatalf("state after Retry = %+v, want publishing", got)
	}
	if done, err := q.CompleteStepAt(job.ID, step1.Index, 200, []byte(`{"uri":"at://rec/space","cid":"bafyreirecord"}`)); err != nil || !done {
		t.Fatalf("valid record receipt = (%v, %v), want (true, nil)", done, err)
	}
}

func TestRetryFailedJobAcrossRestart(t *testing.T) {
	dir := t.TempDir()
	q, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	conv := "at://did:plc:owner/space/app.sippy.temp.conversation/retry"
	recipient, _ := testRecipient(t, "did:plc:alice")
	staging := writeStaging(t, []byte("init"), [][]byte{[]byte("seg0")}, []int64{4000})
	job, err := q.PrepareEncrypted(conv, "did:plc:alice", staging, 0, 0, nil, []groupkeys.Recipient{recipient})
	if err != nil {
		t.Fatal(err)
	}
	step, _, err := q.NextStep(job.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := q.CompleteStepAt(job.ID, step.Index, 400, []byte(`{"error":"InvalidRequest"}`)); err == nil {
		t.Fatal("400 did not fail job")
	}
	if got, _ := q.Get(job.ID); got.State != StateFailed {
		t.Fatalf("state = %q, want failed", got.State)
	}
	if err := q.Retry(job.ID); err != nil {
		t.Fatalf("Retry: %v", err)
	}
	// Simulate process restart by opening a fresh Queue over dir.
	reopened, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	for {
		s, ok, err := reopened.NextStep(job.ID)
		if err != nil {
			t.Fatalf("NextStep after restart: %v", err)
		}
		if !ok {
			break
		}
		var body []byte
		if s.Kind == StepKindBlob {
			body = blobReceipt(t, s.ExpectedRef)
		} else {
			body = []byte(`{"uri":"at://rec/space","cid":"bafyreirecord"}`)
		}
		done, err := reopened.CompleteStepAt(job.ID, s.Index, 200, body)
		if err != nil {
			t.Fatalf("CompleteStepAt(%d): %v", s.Index, err)
		}
		if done {
			break
		}
	}
	if got, _ := reopened.Get(job.ID); got.State != StateDone {
		t.Fatalf("final state = %q, want done", got.State)
	}
}

func TestTwoQueueInstancesOverSameDirCoherence(t *testing.T) {
	dir := t.TempDir()
	fg, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	worker, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	conv := "at://did:plc:owner/space/app.sippy.temp.conversation/twoinst"
	recipient, _ := testRecipient(t, "did:plc:alice")
	staging := writeStaging(t, []byte("init"), [][]byte{[]byte("seg0")}, []int64{4000})

	jobA, err := fg.PrepareEncrypted(conv, "did:plc:alice", staging, 0, 0, nil, []groupkeys.Recipient{recipient})
	if err != nil {
		t.Fatal(err)
	}
	// Worker sees jobA without reopening.
	if len(worker.Pending()) != 1 || worker.Pending()[0].ID != jobA.ID {
		t.Fatalf("worker.Pending() = %+v, want jobA", worker.Pending())
	}
	// Foreground prepares jobB while worker completes jobA step-by-step.
	jobB, err := fg.PrepareEncrypted(conv, "did:plc:alice", staging, 0, 0, nil, []groupkeys.Recipient{recipient})
	if err != nil {
		t.Fatal(err)
	}
	for {
		s, ok, err := worker.NextStep(jobA.ID)
		if err != nil || !ok {
			t.Fatalf("worker NextStep: %v, %v", ok, err)
		}
		body := []byte(`{"uri":"at://rec/space","cid":"bafyreirecord"}`)
		if s.Kind == StepKindBlob {
			body = blobReceipt(t, s.ExpectedRef)
		}
		done, err := worker.CompleteStepAt(jobA.ID, s.Index, 200, body)
		if err != nil {
			t.Fatalf("worker CompleteStepAt: %v", err)
		}
		if done {
			break
		}
	}
	// Worker completing jobA must NOT overwrite/lose jobB, and fg must NOT resurrect jobA.
	pendingFG := fg.Pending()
	if len(pendingFG) != 1 || pendingFG[0].ID != jobB.ID {
		t.Fatalf("fg.Pending() = %+v, want only jobB", pendingFG)
	}
	if err := fg.Cancel(jobB.ID); err != nil {
		t.Fatalf("fg.Cancel(jobB): %v", err)
	}
	if len(worker.Pending()) != 0 {
		t.Fatalf("worker.Pending() after fg.Cancel(jobB) = %+v, want empty", worker.Pending())
	}
}

func TestCompleteStepAuthRejectionBoundedRefreshAndRetry(t *testing.T) {
	newJob := func(t *testing.T) (*Queue, Job, Step) {
		t.Helper()
		q, err := Open(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		conv := "at://did:plc:owner/space/app.sippy.temp.conversation/auth"
		recipient, _ := testRecipient(t, "did:plc:alice")
		staging := writeStaging(t, []byte("init"), [][]byte{[]byte("seg0")}, []int64{5000})
		job, err := q.PrepareEncrypted(conv, "did:plc:alice", staging, 0, 0, nil, []groupkeys.Recipient{recipient})
		if err != nil {
			t.Fatal(err)
		}
		step, ok, err := q.NextStep(job.ID)
		if err != nil || !ok {
			t.Fatalf("NextStep = (%+v, %v, %v)", step, ok, err)
		}
		return q, job, step
	}

	for _, tc := range []struct {
		name        string
		status      int
		body        string
		hasNewNonce bool
		wantNonce   bool
	}{
		{name: "401 invalid_token with nonce header", status: 401, body: `{"error":"invalid_token"}`, hasNewNonce: true},
		{name: "401 auth missing", status: 401, body: `{"error":"AuthMissing"}`, hasNewNonce: false},
		{name: "401 empty no nonce", status: 401, body: `{}`, hasNewNonce: false},
		{name: "400 invalid_token", status: 400, body: `{"error":"invalid_token"}`, hasNewNonce: false},
		{name: "401 empty with new nonce", status: 401, body: `{}`, hasNewNonce: true, wantNonce: true},
		{name: "400 use_dpop_nonce", status: 400, body: `{"error":"use_dpop_nonce"}`, hasNewNonce: false, wantNonce: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			q, job, step := newJob(t)
			done, err := q.CompleteStepWithNonce(job.ID, step.Index, tc.status, []byte(tc.body), tc.hasNewNonce)
			if done {
				t.Fatal("unexpected done")
			}
			if tc.wantNonce {
				if !errors.Is(err, ErrNonceRetry) {
					t.Fatalf("err = %v, want ErrNonceRetry", err)
				}
				return
			}
			if !errors.Is(err, ErrAuthRefreshRequired) || errors.Is(err, ErrNonceRetry) {
				t.Fatalf("err = %v, want ErrAuthRefreshRequired", err)
			}
			got, _ := q.Get(job.ID)
			if got.State == StateFailed || got.AuthRetries != 1 || got.AuthRefreshIssued {
				t.Fatalf("job after first auth rejection = %+v", got)
			}
			if got.LastError == "" {
				t.Fatal("LastError was not recorded on auth rejection")
			}
			again, ok, err := q.NextStep(job.ID)
			if err != nil || !ok || again.ExpectedRef != step.ExpectedRef {
				t.Fatalf("step advanced after auth rejection: %+v %v %v", again, ok, err)
			}
		})
	}

	// Bounded single refresh: claim persisted across restart, second rejection
	// fails the job permanently, Retry resets the auth state.
	dir := t.TempDir()
	q, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	conv := "at://did:plc:owner/space/app.sippy.temp.conversation/auth2"
	recipient, _ := testRecipient(t, "did:plc:alice")
	staging := writeStaging(t, []byte("init"), [][]byte{[]byte("seg0")}, []int64{5000})
	job, err := q.PrepareEncrypted(conv, "did:plc:alice", staging, 0, 0, nil, []groupkeys.Recipient{recipient})
	if err != nil {
		t.Fatal(err)
	}
	step, ok, err := q.NextStep(job.ID)
	if err != nil || !ok {
		t.Fatal(err)
	}
	if _, err := q.CompleteStepWithNonce(job.ID, step.Index, 401, []byte(`{"error":"invalid_token"}`), false); !errors.Is(err, ErrAuthRefreshRequired) {
		t.Fatalf("first 401 err = %v", err)
	}
	// A duplicate stale 401 delivered before UploadRequest claims the refresh
	// must not fail the job prematurely.
	if done, err := q.CompleteStepWithNonce(job.ID, step.Index, 401, []byte(`{"error":"invalid_token"}`), false); done || !errors.Is(err, ErrAuthRefreshRequired) {
		t.Fatalf("duplicate pre-claim 401 = (%v, %v), want ErrAuthRefreshRequired", done, err)
	}
	if got, _ := q.Get(job.ID); got.State == StateFailed || got.AuthRetries != 1 || got.AuthRefreshIssued {
		t.Fatalf("job after duplicate pre-claim 401 = %+v", got)
	}
	claimed, err := q.ClaimAuthRefresh(job.ID)
	if err != nil || !claimed {
		t.Fatalf("ClaimAuthRefresh = %v, %v, want true", claimed, err)
	}
	if claimedAgain, err := q.ClaimAuthRefresh(job.ID); err != nil || claimedAgain {
		t.Fatalf("second ClaimAuthRefresh = %v, %v, want false", claimedAgain, err)
	}
	// Persisted across process restart.
	q2, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if claimedAgain, err := q2.ClaimAuthRefresh(job.ID); err != nil || claimedAgain {
		t.Fatalf("reopened ClaimAuthRefresh = %v, %v, want false", claimedAgain, err)
	}
	// Clear simulates a transient refresh failure; a later attempt can claim again.
	if err := q2.ClearAuthRefresh(job.ID); err != nil {
		t.Fatal(err)
	}
	if done, err := q2.CompleteStepWithNonce(job.ID, step.Index, 401, []byte(`{"error":"invalid_token"}`), false); done || !errors.Is(err, ErrAuthRefreshRequired) {
		t.Fatalf("401 after transient refresh clear = (%v, %v), want ErrAuthRefreshRequired", done, err)
	}
	if claimedAgain, err := q2.ClaimAuthRefresh(job.ID); err != nil || !claimedAgain {
		t.Fatalf("after Clear ClaimAuthRefresh = %v, %v, want true", claimedAgain, err)
	}
	// Second rejection after the single refresh is permanent and failed.
	done, err := q2.CompleteStepWithNonce(job.ID, step.Index, 401, []byte(`{"error":"invalid_token"}`), false)
	if done || !errors.Is(err, ErrAuthRejected) {
		t.Fatalf("second 401 = (%v, %v), want ErrAuthRejected", done, err)
	}
	got, _ := q2.Get(job.ID)
	if got.State != StateFailed || got.LastError == "" {
		t.Fatalf("job after second 401 = %+v", got)
	}
	// Retry clears auth state and allows a successful completion.
	if err := q2.Retry(job.ID); err != nil {
		t.Fatalf("Retry: %v", err)
	}
	got, _ = q2.Get(job.ID)
	if got.AuthRetries != 0 || got.AuthRefreshIssued || got.State == StateFailed {
		t.Fatalf("job after Retry = %+v", got)
	}
	step, ok, err = q2.NextStep(job.ID)
	if err != nil || !ok {
		t.Fatal(err)
	}
	if _, err := q2.CompleteStepWithNonce(job.ID, step.Index, 200, blobReceipt(t, step.ExpectedRef), false); err != nil {
		t.Fatalf("complete blob after retry: %v", err)
	}
	got, _ = q2.Get(job.ID)
	if got.AuthRetries != 0 || got.AuthRefreshIssued {
		t.Fatalf("auth state not reset after success: %+v", got)
	}
}
