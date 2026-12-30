package service

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"template/internal/common"
	repository "template/internal/modules/uploads/repository"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/google/uuid"
)

func TestCheckPurpose(t *testing.T) {
	for _, tc := range []struct {
		purpose, contentType string
		size                 int64
		ok                   bool
	}{
		{"document", "application/pdf", 5 * mb, true},
		{"document", "application/vnd.openxmlformats-officedocument.wordprocessingml.document", mb, true},
		{"document", "text/plain; charset=utf-8", 1, true},
		{"document", "application/pdf", 100*mb + 1, false}, // over the limit
		{"document", "video/mp4", mb, false},               // wrong type for the purpose
		{"document", "application/pdfx", mb, false},        // exact types are not prefixes
		{"document", "text/html", 1, false},                // would run scripts when opened
		{"image", "image/svg+xml", 1, false},               // would run scripts when opened
		{"image", "image/png", 10 * mb, true},
		{"image", "image/png", 10*mb + 1, false},
		{"video", "video/mp4", 5 * gb, true},
		{"video", "video/mp4", 5*gb + 1, false},
		{"avatar", "image/png", 1, false}, // unknown purpose
		{"image", "not a mime type", 1, false},
	} {
		err := checkPurpose(tc.purpose, tc.contentType, tc.size)
		if (err == nil) != tc.ok {
			t.Errorf("checkPurpose(%q, %q, %d) = %v, want ok=%v", tc.purpose, tc.contentType, tc.size, err, tc.ok)
		}
		if err != nil && !errors.Is(err, ErrInvalidUpload) {
			t.Errorf("checkPurpose error %v does not wrap ErrInvalidUpload", err)
		}
	}
}

func TestPartCountAndSize(t *testing.T) {
	for _, tc := range []struct {
		size     int64
		count    int32
		lastPart int64
	}{
		{ChunkSize, 1, ChunkSize},
		{ChunkSize + 1, 2, 1},
		{3 * ChunkSize, 3, ChunkSize},
		{5 * gb, 640, ChunkSize},
	} {
		if got := partCount(tc.size); got != tc.count {
			t.Errorf("partCount(%d) = %d, want %d", tc.size, got, tc.count)
		}
		if got := partSize(tc.size, tc.count); got != tc.lastPart {
			t.Errorf("partSize(%d, last) = %d, want %d", tc.size, got, tc.lastPart)
		}
		if tc.count > 1 {
			if got := partSize(tc.size, 1); got != ChunkSize {
				t.Errorf("partSize(%d, 1) = %d, want %d", tc.size, got, ChunkSize)
			}
		}
	}
}

func TestCheckCompletedParts(t *testing.T) {
	p := func(n int32, etag string) CompletedPart { return CompletedPart{PartNumber: n, ETag: etag} }
	for _, tc := range []struct {
		name  string
		parts []CompletedPart
		ok    bool
	}{
		{"all parts", []CompletedPart{p(2, "b"), p(1, "a"), p(3, "c")}, true},
		{"missing part", []CompletedPart{p(1, "a"), p(3, "c")}, false},
		{"duplicate part", []CompletedPart{p(1, "a"), p(1, "a"), p(2, "b"), p(3, "c")}, false},
		{"out of range", []CompletedPart{p(1, "a"), p(2, "b"), p(4, "d")}, false},
		{"empty etag", []CompletedPart{p(1, "a"), p(2, ""), p(3, "c")}, false},
		{"no parts", nil, false},
	} {
		if err := checkCompletedParts(tc.parts, 3); (err == nil) != tc.ok {
			t.Errorf("%s: checkCompletedParts = %v, want ok=%v", tc.name, err, tc.ok)
		}
	}
}

// fakeRepo holds one file record. Methods a test does not need are left to the
// embedded (nil) interface and panic if called.
type fakeRepo struct {
	Repository
	file       *repository.File
	deleted    bool
	failed     bool
	released   bool // the cleanup put its claim back
	notPending bool // another request completed or failed the upload meanwhile

	files       []repository.File // what FindOwnedByDeletedUsers finds; nil: file
	limit       int               // the limit FindOwnedByDeletedUsers was given
	deletedKeys []string          // the object keys of the deleted records
}

func (f *fakeRepo) FindByIDAndUser(_ context.Context, _, _ uuid.UUID) (*repository.File, error) {
	return f.file, nil
}

func (f *fakeRepo) Delete(_ context.Context, file *repository.File) error {
	f.deleted = true
	f.deletedKeys = append(f.deletedKeys, file.ObjectKey)
	return nil
}

func (f *fakeRepo) FindStalePending(_ context.Context, _ time.Time, _ int) ([]repository.File, error) {
	return []repository.File{*f.file}, nil
}

func (f *fakeRepo) FindOwnedByDeletedUsers(_ context.Context, limit int) ([]repository.File, error) {
	f.limit = limit
	files := f.files
	if files == nil {
		files = []repository.File{*f.file}
	}
	return files[:min(limit, len(files))], nil
}

func (f *fakeRepo) MarkFailedIfPending(_ context.Context, _ uuid.UUID) (bool, error) {
	if f.notPending {
		return false, nil
	}
	f.failed = true
	return true, nil
}

func (f *fakeRepo) ClaimStale(ctx context.Context, id uuid.UUID) (bool, error) {
	return f.MarkFailedIfPending(ctx, id)
}

func (f *fakeRepo) ReleaseStale(_ context.Context, _ uuid.UUID) error {
	f.released = true
	return nil
}

func (f *fakeRepo) CompleteIfPending(_ context.Context, file *repository.File) (bool, error) {
	f.file = file
	return true, nil
}

// fakeStorage starts an S3 endpoint that answers every request with handler and
// returns the clients the service uses. Retries are off, so one answer is final.
func fakeStorage(t *testing.T, handler http.HandlerFunc) *common.S3 {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	client := s3.New(s3.Options{
		BaseEndpoint:     aws.String(srv.URL),
		Region:           "us-east-1",
		Credentials:      credentials.NewStaticCredentialsProvider("test", "test", ""),
		UsePathStyle:     true,
		RetryMaxAttempts: 1,
	})
	return &common.S3{Client: client, Presign: s3.NewPresignClient(client)}
}

// s3Error writes an S3 error response such as 403 AccessDenied.
func s3Error(w http.ResponseWriter, status int, code string) {
	w.Header().Set("Content-Type", "application/xml")
	w.WriteHeader(status)
	_, _ = fmt.Fprintf(w, `<?xml version="1.0" encoding="UTF-8"?><Error><Code>%s</Code><Message>%s</Message></Error>`, code, code)
}

// answer is one response of the fake storage: a status and, for an error, its S3
// code (none: an empty body).
type answer struct {
	status int
	code   string
}

// objectStore is a fake storage holding the object u/a.pdf. It answers
// AbortMultipartUpload with abort and DeleteObject with del, and records the calls
// in order.
func objectStore(t *testing.T, abort, del answer, calls *[]string) *common.S3 {
	return fakeStorage(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodDelete || r.URL.Path != "/uploads/u/a.pdf" {
			t.Errorf("unexpected storage request %s %s", r.Method, r.URL)
		}
		op, a := "delete", del
		if r.URL.Query().Has("uploadId") {
			op, a = "abort", abort
		}
		*calls = append(*calls, op)
		if a.code == "" {
			w.WriteHeader(a.status)
			return
		}
		s3Error(w, a.status, a.code)
	})
}

// Abort deletes the record only when the object is gone from storage, so a failed
// delete can be retried instead of leaving an object without a record. When the
// multipart upload is gone, an earlier complete may have assembled the object, so
// the key is deleted too.
func TestAbortKeepsTheRecordWhenStorageFails(t *testing.T) {
	gone, deleted := answer{http.StatusNotFound, "NoSuchUpload"}, answer{http.StatusNoContent, ""}
	for _, tc := range []struct {
		name        string
		multipart   bool // pending multipart: Abort calls AbortMultipartUpload first
		abort, del  answer
		wantCalls   []string
		wantErr     bool
		wantDeleted bool
	}{
		{"object deleted", false, answer{}, deleted, []string{"delete"}, false, true},
		{"object already gone", false, answer{}, answer{http.StatusNotFound, "NoSuchKey"}, []string{"delete"}, false, true},
		{"object gone, empty 404", false, answer{}, answer{http.StatusNotFound, ""}, []string{"delete"}, false, true},
		{"object gone, 404 with another code", false, answer{}, answer{http.StatusNotFound, "ResourceNotFound"}, []string{"delete"}, false, true},
		{"delete refused", false, answer{}, answer{http.StatusForbidden, "AccessDenied"}, []string{"delete"}, true, false},
		{"bucket missing", false, answer{}, answer{http.StatusNotFound, "NoSuchBucket"}, []string{"delete"}, true, false},
		{"upload aborted", true, deleted, answer{}, []string{"abort"}, false, true},
		{"upload already assembled", true, gone, deleted, []string{"abort", "delete"}, false, true},
		{"upload and object gone", true, gone, answer{http.StatusNotFound, "NoSuchKey"}, []string{"abort", "delete"}, false, true},
		{"upload and object gone, empty 404s", true, answer{http.StatusNotFound, ""}, answer{http.StatusNotFound, ""}, []string{"abort", "delete"}, false, true},
		{"upload gone, 404 with another code", true, answer{http.StatusNotFound, "ResourceNotFound"}, deleted, []string{"abort", "delete"}, false, true},
		{"abort fails", true, answer{http.StatusInternalServerError, "InternalError"}, answer{}, []string{"abort"}, true, false},
		{"abort finds no bucket", true, answer{http.StatusNotFound, "NoSuchBucket"}, answer{}, []string{"abort"}, true, false},
		{"assembled object not deleted", true, gone, answer{http.StatusForbidden, "AccessDenied"}, []string{"abort", "delete"}, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls []string
			storage := objectStore(t, tc.abort, tc.del, &calls)
			file := &repository.File{Bucket: "uploads", ObjectKey: "u/a.pdf", Status: repository.StatusCompleted}
			if tc.multipart {
				file.Status, file.S3UploadID = repository.StatusPending, "upload-1"
			}
			repo := &fakeRepo{file: file}
			svc := New(repo, storage, Config{Bucket: "uploads"})

			err := svc.Abort(context.Background(), uuid.New(), uuid.New())
			if (err != nil) != tc.wantErr {
				t.Errorf("Abort error = %v, want error: %v", err, tc.wantErr)
			}
			if !slices.Equal(calls, tc.wantCalls) {
				t.Errorf("storage calls = %v, want %v", calls, tc.wantCalls)
			}
			if repo.deleted != tc.wantDeleted {
				t.Errorf("record deleted = %v, want %v", repo.deleted, tc.wantDeleted)
			}
		})
	}
}

// The cleanup job removes a stale multipart upload the same way: an object that an
// earlier complete assembled is deleted before the record, and a record whose
// object cannot be deleted is kept and put back to pending for the next round.
func TestCleanupDeletesAnAssembledObject(t *testing.T) {
	for _, tc := range []struct {
		name        string
		del         answer
		wantCleaned int
	}{
		{"object deleted", answer{http.StatusNoContent, ""}, 1},
		{"delete refused", answer{http.StatusForbidden, "AccessDenied"}, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls []string
			storage := objectStore(t, answer{http.StatusNotFound, "NoSuchUpload"}, tc.del, &calls)
			repo := &fakeRepo{file: &repository.File{
				Bucket: "uploads", ObjectKey: "u/a.pdf", Status: repository.StatusPending, S3UploadID: "upload-1",
			}}
			svc := New(repo, storage, Config{Bucket: "uploads"})

			n, err := svc.CleanupStale(context.Background(), time.Hour)
			if err != nil || n != tc.wantCleaned {
				t.Errorf("CleanupStale = %d, %v; want %d cleaned", n, err, tc.wantCleaned)
			}
			if want := []string{"abort", "delete"}; !slices.Equal(calls, want) {
				t.Errorf("storage calls = %v, want %v", calls, want)
			}
			if repo.deleted != (tc.wantCleaned == 1) {
				t.Errorf("record deleted = %v, want %v", repo.deleted, tc.wantCleaned == 1)
			}
			if repo.released != (tc.wantCleaned == 0) {
				t.Errorf("claim put back = %v, want %v", repo.released, tc.wantCleaned == 0)
			}
		})
	}
}

// The uploads of a deleted user are removed like the user's own DELETE would: a
// pending multipart upload is aborted, any other object deleted, and then the
// record. The upload is not marked failed, so a pending one is still swept by
// CleanupStale later. A record whose object cannot be deleted is kept for the next
// round.
func TestCleanupRemovesTheUploadsOfDeletedUsers(t *testing.T) {
	ok := answer{http.StatusNoContent, ""}
	for _, tc := range []struct {
		name        string
		status      string
		uploadID    string
		del         answer
		wantCalls   []string
		wantRemoved int
	}{
		{"completed upload", repository.StatusCompleted, "", ok, []string{"delete"}, 1},
		{"pending single upload", repository.StatusPending, "", ok, []string{"delete"}, 1},
		{"pending multipart upload", repository.StatusPending, "upload-1", answer{}, []string{"abort"}, 1},
		{"completed multipart upload", repository.StatusCompleted, "upload-1", ok, []string{"delete"}, 1},
		{"delete refused", repository.StatusCompleted, "", answer{http.StatusForbidden, "AccessDenied"}, []string{"delete"}, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls []string
			storage := objectStore(t, ok, tc.del, &calls)
			repo := &fakeRepo{file: &repository.File{
				Bucket: "uploads", ObjectKey: "u/a.pdf", Status: tc.status, S3UploadID: tc.uploadID,
			}}
			svc := New(repo, storage, Config{Bucket: "uploads"})

			n, err := svc.CleanupDeletedUsers(context.Background())
			if err != nil || n != tc.wantRemoved {
				t.Errorf("CleanupDeletedUsers = %d, %v; want %d removed", n, err, tc.wantRemoved)
			}
			if !slices.Equal(calls, tc.wantCalls) {
				t.Errorf("storage calls = %v, want %v", calls, tc.wantCalls)
			}
			if repo.deleted != (tc.wantRemoved == 1) {
				t.Errorf("record deleted = %v, want %v", repo.deleted, tc.wantRemoved == 1)
			}
			if repo.failed {
				t.Error("the upload was marked failed")
			}
		})
	}
}

// An upload whose object cannot be deleted does not stop the round: it keeps its
// record, and the next upload is still removed. A round asks for at most 1000
// uploads.
func TestCleanupOfDeletedUsersGoesOnAfterAFailure(t *testing.T) {
	var calls []string
	storage := fakeStorage(t, func(w http.ResponseWriter, r *http.Request) {
		calls = append(calls, r.Method+" "+r.URL.Path)
		if r.URL.Path == "/uploads/u/a.pdf" {
			s3Error(w, http.StatusForbidden, "AccessDenied")
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	repo := &fakeRepo{files: []repository.File{
		{Bucket: "uploads", ObjectKey: "u/a.pdf", Status: repository.StatusCompleted},
		{Bucket: "uploads", ObjectKey: "u/b.pdf", Status: repository.StatusCompleted},
	}}
	svc := New(repo, storage, Config{Bucket: "uploads"})

	n, err := svc.CleanupDeletedUsers(context.Background())
	if err != nil || n != 1 {
		t.Errorf("CleanupDeletedUsers = %d, %v; want 1 removed", n, err)
	}
	if want := []string{"DELETE /uploads/u/a.pdf", "DELETE /uploads/u/b.pdf"}; !slices.Equal(calls, want) {
		t.Errorf("storage calls = %v, want %v", calls, want)
	}
	if want := []string{"u/b.pdf"}; !slices.Equal(repo.deletedKeys, want) {
		t.Errorf("deleted records = %v, want %v", repo.deletedKeys, want)
	}
	if repo.limit != 1000 {
		t.Errorf("FindOwnedByDeletedUsers limit = %d, want 1000", repo.limit)
	}
}

// One request signs at most as many parts as the upload has, so a long list of
// repeated part numbers is refused before anything is signed.
func TestSignPartsCapsTheList(t *testing.T) {
	storage := fakeStorage(t, func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("unexpected storage request %s %s", r.Method, r.URL) // presigning needs none
	})
	repo := &fakeRepo{file: &repository.File{
		Bucket: "uploads", ObjectKey: "u/big.pdf", Size: ChunkSize + 1, // two parts
		Status: repository.StatusPending, S3UploadID: "upload-1",
	}}
	svc := New(repo, storage, Config{Bucket: "uploads", PresignExpiry: time.Minute})

	for _, tc := range []struct {
		parts []int32
		ok    bool
	}{
		{[]int32{2, 1}, true},
		{[]int32{1, 1}, true}, // a retry may sign a part again
		{[]int32{1, 1, 1}, false},
	} {
		signed, err := svc.SignParts(context.Background(), uuid.New(), uuid.New(), tc.parts)
		if tc.ok && (err != nil || len(signed) != len(tc.parts)) {
			t.Errorf("SignParts(%v) = %d URLs, %v; want %d URLs", tc.parts, len(signed), err, len(tc.parts))
		}
		if !tc.ok && (!errors.Is(err, ErrInvalidUpload) || signed != nil) {
			t.Errorf("SignParts(%v) = %d URLs, %v; want ErrInvalidUpload", tc.parts, len(signed), err)
		}
	}
}

// A complete retried after an earlier one already assembled the object gets
// NoSuchUpload from storage; it goes on to check the object instead of failing.
func TestCompleteAfterStorageAssembledTheObject(t *testing.T) {
	const size = ChunkSize + 1 // two parts
	for _, tc := range []struct {
		name       string
		headStatus int
		wantErr    error
	}{
		{"object exists", http.StatusOK, nil},
		{"object missing", http.StatusNotFound, ErrInvalidUpload},
	} {
		t.Run(tc.name, func(t *testing.T) {
			storage := fakeStorage(t, func(w http.ResponseWriter, r *http.Request) {
				switch r.Method {
				case http.MethodPost: // CompleteMultipartUpload
					s3Error(w, http.StatusNotFound, "NoSuchUpload")
				case http.MethodHead:
					w.Header().Set("Content-Length", fmt.Sprint(size))
					w.WriteHeader(tc.headStatus)
				default:
					t.Errorf("unexpected storage request %s %s", r.Method, r.URL)
				}
			})
			repo := &fakeRepo{file: &repository.File{
				Bucket: "uploads", ObjectKey: "u/big.pdf", Size: size,
				Status: repository.StatusPending, S3UploadID: "upload-1",
			}}
			svc := New(repo, storage, Config{Bucket: "uploads"})

			parts := []CompletedPart{{PartNumber: 1, ETag: "a"}, {PartNumber: 2, ETag: "b"}}
			file, err := svc.Complete(context.Background(), uuid.New(), uuid.New(), parts)
			if tc.wantErr != nil {
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("Complete error = %v, want %v", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("Complete error = %v, want the upload completed", err)
			}
			if file.Status != repository.StatusCompleted || repo.file.Status != repository.StatusCompleted {
				t.Errorf("status = %q, want completed", file.Status)
			}
		})
	}
}

// complete checks the content type the store reports against the purpose, as
// Initiate did with the declared one: a store that does not enforce the signed
// Content-Type may hold an image as text/html, which downloads would serve as a
// web page. Such an object is deleted and the upload marked failed.
func TestCompleteChecksTheStoredContentType(t *testing.T) {
	for _, tc := range []struct {
		stored string // the Content-Type the store reports; "" reports none
		ok     bool
	}{
		{"image/png", true},
		{"", true}, // the declared type stays
		{"text/html", false},
		{"image/svg+xml", false},
	} {
		t.Run(cmp.Or(tc.stored, "none"), func(t *testing.T) {
			deleted := false
			storage := fakeStorage(t, func(w http.ResponseWriter, r *http.Request) {
				switch r.Method {
				case http.MethodHead:
					w.Header().Set("Content-Length", "1000")
					if tc.stored != "" {
						w.Header().Set("Content-Type", tc.stored)
					}
					w.WriteHeader(http.StatusOK)
				case http.MethodDelete:
					deleted = true
					w.WriteHeader(http.StatusNoContent)
				default:
					t.Errorf("unexpected storage request %s %s", r.Method, r.URL)
				}
			})
			repo := &fakeRepo{file: &repository.File{
				Bucket: "uploads", ObjectKey: "u/a.png", Purpose: "image", ContentType: "image/png", Size: 1000,
				Status: repository.StatusPending,
			}}
			svc := New(repo, storage, Config{Bucket: "uploads"})

			file, err := svc.Complete(context.Background(), uuid.New(), uuid.New(), nil)
			if tc.ok {
				if err != nil || file.Status != repository.StatusCompleted || file.ContentType != cmp.Or(tc.stored, "image/png") {
					t.Errorf("Complete = %+v, %v; want completed as %s", file, err, cmp.Or(tc.stored, "image/png"))
				}
				if deleted || repo.failed {
					t.Errorf("object deleted = %v, upload failed = %v; want neither", deleted, repo.failed)
				}
				return
			}
			if !errors.Is(err, ErrInvalidUpload) || repo.file.Status == repository.StatusCompleted {
				t.Errorf("Complete = %+v, %v; want ErrInvalidUpload and not completed", file, err)
			}
			if !deleted || !repo.failed {
				t.Errorf("object deleted = %v, upload failed = %v; want both", deleted, repo.failed)
			}
		})
	}
}

// complete marks a refused upload failed only once its object is gone. When the
// store cannot delete the object, the upload stays pending, so a retried complete
// or the cleanup job deletes it later; and an upload another request completed
// meanwhile is not marked failed.
func TestCompleteFailsTheUploadOnlyOnceTheObjectIsGone(t *testing.T) {
	for _, tc := range []struct {
		name       string
		del        answer
		notPending bool
		wantErr    error // nil: an error from storage, not ErrInvalidUpload
		wantFailed bool
	}{
		{"object deleted", answer{http.StatusNoContent, ""}, false, ErrInvalidUpload, true},
		{"object already gone", answer{http.StatusNotFound, "NoSuchKey"}, false, ErrInvalidUpload, true},
		{"delete refused", answer{http.StatusForbidden, "AccessDenied"}, false, nil, false},
		{"completed meanwhile", answer{http.StatusNoContent, ""}, true, ErrUploadNotPending, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			storage := fakeStorage(t, func(w http.ResponseWriter, r *http.Request) {
				switch r.Method {
				case http.MethodHead:
					w.Header().Set("Content-Length", "1000")
					w.Header().Set("Content-Type", "text/html")
					w.WriteHeader(http.StatusOK)
				case http.MethodDelete:
					if tc.del.code == "" {
						w.WriteHeader(tc.del.status)
						return
					}
					s3Error(w, tc.del.status, tc.del.code)
				default:
					t.Errorf("unexpected storage request %s %s", r.Method, r.URL)
				}
			})
			repo := &fakeRepo{notPending: tc.notPending, file: &repository.File{
				Bucket: "uploads", ObjectKey: "u/a.png", Purpose: "image", ContentType: "image/png", Size: 1000,
				Status: repository.StatusPending,
			}}
			svc := New(repo, storage, Config{Bucket: "uploads"})

			_, err := svc.Complete(context.Background(), uuid.New(), uuid.New(), nil)
			if tc.wantErr != nil && !errors.Is(err, tc.wantErr) {
				t.Errorf("Complete error = %v, want %v", err, tc.wantErr)
			}
			if tc.wantErr == nil && (err == nil || errors.Is(err, ErrInvalidUpload)) {
				t.Errorf("Complete error = %v, want the storage error", err)
			}
			if repo.failed != tc.wantFailed {
				t.Errorf("upload failed = %v, want %v", repo.failed, tc.wantFailed)
			}
		})
	}
}
