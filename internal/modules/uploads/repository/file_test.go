package repository

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"template/internal/common"
	"template/internal/common/pgtest"
	"template/internal/common/types"

	"github.com/google/uuid"
	"gorm.io/gorm"
)

// These tests run against PostgreSQL (see pgtest). Every file gets a random owner
// or object key of its own.

// newFile returns an unsaved pending upload of the user with a unique object key.
func newFile(userID uuid.UUID) *File {
	return &File{
		UserID: userID, Bucket: "uploads", ObjectKey: userID.String() + "/" + uuid.NewString() + "/a.pdf",
		Filename: "a.pdf", Purpose: "document", Status: StatusPending,
	}
}

// createFiles saves the files.
func createFiles(t *testing.T, repo *Repository, files ...*File) {
	t.Helper()
	for _, f := range files {
		if err := repo.Create(t.Context(), f); err != nil {
			t.Fatalf("create file: %v", err)
		}
	}
}

func ids(files []File) []uuid.UUID {
	out := make([]uuid.UUID, len(files))
	for i, f := range files {
		out[i] = f.ID
	}
	return out
}

// Files are found and listed for their owner only, and deleted files are left out.
func TestFileQueriesKeepToTheOwner(t *testing.T) {
	ctx := t.Context()
	db := pgtest.DB(t)
	repo := New(db)
	owner, stranger := uuid.New(), uuid.New()
	older, newer, deleted, theirs := newFile(owner), newFile(owner), newFile(owner), newFile(stranger)
	createFiles(t, repo, older, newer, deleted, theirs)
	if err := repo.Delete(ctx, deleted); err != nil {
		t.Fatal(err)
	}

	if _, err := repo.FindByIDAndUser(ctx, older.ID, stranger); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Errorf("another user's file: %v, want gorm.ErrRecordNotFound", err)
	}
	if found, err := repo.FindByIDAndUser(ctx, older.ID, owner); err != nil || found.ObjectKey != older.ObjectKey {
		t.Errorf("own file = %v, %v; want %s", found, err, older.ObjectKey)
	}
	if _, err := repo.FindByID(ctx, deleted.ID); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Errorf("deleted file: %v, want gorm.ErrRecordNotFound", err)
	}

	page, err := common.Paginate[File](ctx, repo.BaseQueryByUser(owner), &types.PaginationQuery{})
	if err != nil {
		t.Fatal(err)
	}
	if want := []uuid.UUID{newer.ID, older.ID}; !slices.Equal(ids(page.Items), want) || page.Meta.TotalCount != 2 {
		t.Errorf("owner's list = %v (total %d), want %v", ids(page.Items), page.Meta.TotalCount, want)
	}

	// An object key belongs to one record. The insert runs in a savepoint, so the
	// expected error does not abort the test's transaction.
	twin := newFile(stranger)
	twin.ObjectKey = older.ObjectKey
	if err := db.Transaction(func(tx *gorm.DB) error { return New(tx).Create(ctx, twin) }); !errors.Is(err, gorm.ErrDuplicatedKey) {
		t.Errorf("second record of an object key: %v, want gorm.ErrDuplicatedKey", err)
	}
}

// Completing and failing an upload both claim a pending record: the first wins,
// and the other changes nothing.
func TestCompleteAndFailOnlyPendingUploads(t *testing.T) {
	ctx := t.Context()
	repo := New(pgtest.DB(t))
	owner := uuid.New()
	completed, failed := newFile(owner), newFile(owner)
	createFiles(t, repo, completed, failed)

	completed.Size, completed.ContentType = 42, "application/pdf"
	if ok, err := repo.CompleteIfPending(ctx, completed); err != nil || !ok {
		t.Fatalf("CompleteIfPending = %v, %v; want true", ok, err)
	}
	if ok, err := repo.CompleteIfPending(ctx, completed); err != nil || ok {
		t.Errorf("second CompleteIfPending = %v, %v; want false", ok, err)
	}
	if ok, err := repo.MarkFailedIfPending(ctx, completed.ID); err != nil || ok {
		t.Errorf("MarkFailedIfPending after complete = %v, %v; want false", ok, err)
	}

	if ok, err := repo.MarkFailedIfPending(ctx, failed.ID); err != nil || !ok {
		t.Fatalf("MarkFailedIfPending = %v, %v; want true", ok, err)
	}
	failed.Size = 42
	if ok, err := repo.CompleteIfPending(ctx, failed); err != nil || ok {
		t.Errorf("CompleteIfPending after fail = %v, %v; want false", ok, err)
	}

	for file, want := range map[*File]File{
		completed: {Status: StatusCompleted, Size: 42, ContentType: "application/pdf"},
		failed:    {Status: StatusFailed},
	} {
		stored, err := repo.FindByID(ctx, file.ID)
		if err != nil {
			t.Fatal(err)
		}
		if stored.Status != want.Status || stored.Size != want.Size || stored.ContentType != want.ContentType {
			t.Errorf("stored %s/%d/%q, want %s/%d/%q",
				stored.Status, stored.Size, stored.ContentType, want.Status, want.Size, want.ContentType)
		}
	}
}

// The cleanup job (service.CleanupStale) finds the pending uploads created before
// its cutoff, oldest first, claims each by marking it failed, and deletes its
// record once the object is gone. An upload completed meanwhile is not claimed.
// A pending upload that was deleted is found and claimed too, since its PUT URL
// may have stored an object after the delete; a deleted upload that completed is
// not. A claim whose object could not be removed is put back for the next round.
func TestCleanupOfUploadsThatNeverCompleted(t *testing.T) {
	ctx := t.Context()
	repo := New(pgtest.DB(t))
	// On a day long past, so no other upload is created before the cutoff.
	day := time.Date(2001, 2, 3, 0, 0, 0, 0, time.UTC)
	cutoff := day.Add(12 * time.Hour)
	owner := uuid.New()
	files := map[string]*File{}
	for name, f := range map[string]struct {
		status  string
		hour    time.Duration
		deleted bool
	}{
		"oldest":            {StatusPending, 1, false},
		"old":               {StatusPending, 2, false},
		"deleted":           {StatusPending, 3, true},
		"recent":            {StatusPending, 13, false}, // after the cutoff
		"completed":         {StatusCompleted, 1, false},
		"failed":            {StatusFailed, 1, false},
		"deleted completed": {StatusCompleted, 1, true},
	} {
		file := newFile(owner)
		file.Status, file.CreatedAt = f.status, day.Add(f.hour*time.Hour)
		createFiles(t, repo, file)
		if f.deleted {
			if err := repo.Delete(ctx, file); err != nil {
				t.Fatal(err)
			}
		}
		files[name] = file
	}

	stale, err := repo.FindStalePending(ctx, cutoff, 10)
	if err != nil {
		t.Fatal(err)
	}
	if want := []uuid.UUID{files["oldest"].ID, files["old"].ID, files["deleted"].ID}; !slices.Equal(ids(stale), want) {
		t.Errorf("FindStalePending = %v, want the oldest, the old, and the deleted pending upload %v", ids(stale), want)
	}
	stale, err = repo.FindStalePending(ctx, cutoff, 1)
	if err != nil {
		t.Fatal(err)
	}
	if want := []uuid.UUID{files["oldest"].ID}; !slices.Equal(ids(stale), want) {
		t.Errorf("FindStalePending with limit 1 = %v, want the oldest %v", ids(stale), want)
	}

	if ok, err := repo.ClaimStale(ctx, files["oldest"].ID); err != nil || !ok {
		t.Fatalf("claiming the oldest = %v, %v; want true", ok, err)
	}
	if err := repo.Delete(ctx, files["oldest"]); err != nil {
		t.Fatal(err)
	}
	// The client completes the old upload before the job claims it.
	if ok, err := repo.CompleteIfPending(ctx, files["old"]); err != nil || !ok {
		t.Fatalf("completing the old upload = %v, %v; want true", ok, err)
	}
	if ok, err := repo.ClaimStale(ctx, files["old"].ID); err != nil || ok {
		t.Errorf("claiming the completed upload = %v, %v; want false", ok, err)
	}
	// A complete that fails while the upload is deleted leaves it pending, so the job
	// still removes an object stored after the delete.
	if ok, err := repo.MarkFailedIfPending(ctx, files["deleted"].ID); err != nil || ok {
		t.Errorf("failing the deleted upload = %v, %v; want false", ok, err)
	}
	// The job claims the deleted upload like the others. When its object cannot be
	// removed, the claim is put back and the next round finds the upload again.
	if ok, err := repo.ClaimStale(ctx, files["deleted"].ID); err != nil || !ok {
		t.Fatalf("claiming the deleted upload = %v, %v; want true", ok, err)
	}
	if err := repo.ReleaseStale(ctx, files["deleted"].ID); err != nil {
		t.Fatal(err)
	}
	stale, err = repo.FindStalePending(ctx, cutoff, 10)
	if err != nil {
		t.Fatal(err)
	}
	if want := []uuid.UUID{files["deleted"].ID}; !slices.Equal(ids(stale), want) {
		t.Errorf("FindStalePending after a failed removal = %v, want the deleted upload again %v", ids(stale), want)
	}
	// The next round removes the object; deleting the record again is no error.
	if ok, err := repo.ClaimStale(ctx, files["deleted"].ID); err != nil || !ok {
		t.Fatalf("claiming the deleted upload again = %v, %v; want true", ok, err)
	}
	if err := repo.Delete(ctx, files["deleted"]); err != nil {
		t.Fatal(err)
	}

	stale, err = repo.FindStalePending(ctx, cutoff, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(stale) != 0 {
		t.Errorf("FindStalePending after the cleanup = %v, want none", ids(stale))
	}
}

// The cleanup job (service.CleanupDeletedUsers) finds the uploads of deleted
// users, oldest first, and soft-deletes each once its object is gone; a removed
// upload is not found again. Uploads of active users, and of owners without a
// user row, are left alone.
func TestFindOwnedByDeletedUsers(t *testing.T) {
	ctx := t.Context()
	db := pgtest.DB(t)
	repo := New(db)
	createUser := func() uuid.UUID {
		t.Helper()
		id := uuid.New()
		err := db.Exec(`INSERT INTO "user".users (id, email, password, name) VALUES (?, ?, '', 'Test')`,
			id, "user-"+uuid.NewString()+"@example.com").Error
		if err != nil {
			t.Fatalf("create user: %v", err)
		}
		return id
	}
	gone, active := createUser(), createUser()
	if err := db.Exec(`UPDATE "user".users SET deleted_at = now() WHERE id = ?`, gone).Error; err != nil {
		t.Fatal(err)
	}
	older, newer, removed, kept, orphan := newFile(gone), newFile(gone), newFile(gone), newFile(active), newFile(uuid.New())
	// One hour apart, in this order: the removed upload is the oldest.
	day := time.Date(2001, 2, 3, 0, 0, 0, 0, time.UTC)
	for i, f := range []*File{removed, older, newer, kept, orphan} {
		f.CreatedAt = day.Add(time.Duration(i) * time.Hour)
	}
	newer.Status = StatusCompleted
	createFiles(t, repo, older, newer, removed, kept, orphan)
	if err := repo.Delete(ctx, removed); err != nil {
		t.Fatal(err)
	}

	found, err := repo.FindOwnedByDeletedUsers(ctx, 10)
	if err != nil {
		t.Fatal(err)
	}
	if want := []uuid.UUID{older.ID, newer.ID}; !slices.Equal(ids(found), want) {
		t.Errorf("FindOwnedByDeletedUsers = %v, want the deleted user's uploads %v", ids(found), want)
	}
	found, err = repo.FindOwnedByDeletedUsers(ctx, 1)
	if err != nil {
		t.Fatal(err)
	}
	if want := []uuid.UUID{older.ID}; !slices.Equal(ids(found), want) {
		t.Errorf("FindOwnedByDeletedUsers with limit 1 = %v, want the older %v", ids(found), want)
	}

	for _, f := range []*File{older, newer} {
		if err := repo.Delete(ctx, f); err != nil {
			t.Fatal(err)
		}
	}
	found, err = repo.FindOwnedByDeletedUsers(ctx, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(found) != 0 {
		t.Errorf("FindOwnedByDeletedUsers after the cleanup = %v, want none", ids(found))
	}
}

// The hourly scan of FindStalePending has an index, so it does not read the
// whole table. Sequential scans are turned off, as the planner would rightly pick
// one for the test's nearly empty table.
func TestTheStaleUploadScanUsesAnIndex(t *testing.T) {
	db := pgtest.DB(t)
	if err := db.Exec("SET LOCAL enable_seqscan = off").Error; err != nil {
		t.Fatal(err)
	}
	var plan []string
	err := db.Raw(`EXPLAIN SELECT * FROM uploads.files WHERE status = ? AND created_at < ? ORDER BY created_at LIMIT 1000`,
		StatusPending, time.Now()).Scan(&plan).Error
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(plan, "\n"), "idx_uploads_files_status_created_at") {
		t.Errorf("plan does not use idx_uploads_files_status_created_at:\n%s", strings.Join(plan, "\n"))
	}
}
