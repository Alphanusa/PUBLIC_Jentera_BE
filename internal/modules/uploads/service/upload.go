package service

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"path"
	"sort"
	"strings"
	"time"

	"template/internal/common"
	repository "template/internal/modules/uploads/repository"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	s3types "github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/google/uuid"
	"gorm.io/gorm"
)

// ChunkSize adalah ukuran tiap part multipart (juga ambang single-PUT vs multipart).
// Harus >= 5 MB agar valid sebagai part S3 (kecuali part terakhir).
const ChunkSize int64 = 8 * 1024 * 1024 // 8 MB

// ErrStorageDisabled dikembalikan bila object storage belum dikonfigurasi (S3_ENDPOINT kosong).
var ErrStorageDisabled = errors.New("object storage is not configured")

// ErrInvalidUpload membungkus semua error karena input client (dijawab 400).
var ErrInvalidUpload = errors.New("invalid upload")

// ErrNotMultipart dikembalikan saat operasi multipart dipanggil pada upload single-PUT.
var ErrNotMultipart = fmt.Errorf("%w: upload is not a multipart upload", ErrInvalidUpload)

// ErrUploadNotPending dikembalikan saat sign/complete dipanggil pada upload yang sudah
// selesai atau gagal (dijawab 409).
var ErrUploadNotPending = errors.New("upload is not pending")

// Repository adalah query file yang dipakai service ini.
// *repository.Repository memenuhinya.
type Repository interface {
	Create(ctx context.Context, file *repository.File) error
	FindByIDAndUser(ctx context.Context, id, userID uuid.UUID) (*repository.File, error)
	CompleteIfPending(ctx context.Context, file *repository.File) (bool, error)
	MarkFailedIfPending(ctx context.Context, id uuid.UUID) (bool, error)
	ClaimStale(ctx context.Context, id uuid.UUID) (bool, error)
	ReleaseStale(ctx context.Context, id uuid.UUID) error
	FindStalePending(ctx context.Context, before time.Time, limit int) ([]repository.File, error)
	FindOwnedByDeletedUsers(ctx context.Context, limit int) ([]repository.File, error)
	Delete(ctx context.Context, file *repository.File) error
	BaseQueryByUser(userID uuid.UUID) *gorm.DB
}

// Config berisi pengaturan storage dari env.
type Config struct {
	Bucket        string
	PresignExpiry time.Duration
}

// Service menangani upload langsung ke S3 lewat presigned URL.
type Service struct {
	repo Repository
	s3   *common.S3 // nil: storage belum dikonfigurasi, uploads mati
	cfg  Config
}

// New membuat Service uploads. storage boleh nil; semua operasi lalu mengembalikan
// ErrStorageDisabled.
func New(repo Repository, storage *common.S3, cfg Config) *Service {
	return &Service{repo: repo, s3: storage, cfg: cfg}
}

// Enabled melaporkan apakah object storage sudah dikonfigurasi.
func (s *Service) Enabled() bool {
	return s.s3 != nil
}

func invalid(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalidUpload, fmt.Sprintf(format, args...))
}

// InitiateResult adalah instruksi untuk client memulai upload.
type InitiateResult struct {
	ID        uuid.UUID `json:"id"`
	Strategy  string    `json:"strategy"` // "single" | "multipart"
	Bucket    string    `json:"bucket"`
	Key       string    `json:"key"`
	ChunkSize int64     `json:"chunk_size"`
	PutURL    string    `json:"put_url,omitempty"` // hanya untuk strategy "single"
}

// SignedPart adalah presigned URL untuk satu part multipart.
type SignedPart struct {
	PartNumber int32  `json:"part_number"`
	URL        string `json:"url"`
}

// CompletedPart adalah bukti sebuah part sudah ter-upload (dikirim client saat complete).
type CompletedPart struct {
	PartNumber int32  `json:"part_number"`
	ETag       string `json:"etag"`
}

func (s *Service) presignExpiry() func(*s3.PresignOptions) {
	return s3.WithPresignExpires(s.cfg.PresignExpiry)
}

// partCount adalah jumlah part multipart untuk file berukuran size.
func partCount(size int64) int32 {
	return int32((size + ChunkSize - 1) / ChunkSize)
}

// partSize adalah ukuran part ke-pn (1-based); part terakhir berisi sisa ukuran.
func partSize(size int64, pn int32) int64 {
	if pn == partCount(size) {
		return size - int64(pn-1)*ChunkSize
	}
	return ChunkSize
}

// checkCompletedParts memastikan client mengirim tepat part 1..n, masing-masing dengan ETag.
func checkCompletedParts(parts []CompletedPart, n int32) error {
	seen := make(map[int32]bool, len(parts))
	for _, p := range parts {
		if p.PartNumber < 1 || p.PartNumber > n || seen[p.PartNumber] || p.ETag == "" {
			return invalid("parts must be exactly 1-%d, each with an etag", n)
		}
		seen[p.PartNumber] = true
	}
	if int32(len(seen)) != n {
		return invalid("parts must be exactly 1-%d, each with an etag", n)
	}
	return nil
}

// buildObjectKey menghasilkan key unik dan aman untuk sebuah objek.
func buildObjectKey(userID uuid.UUID, filename string) string {
	safe := path.Base(strings.TrimSpace(filename))
	safe = strings.ReplaceAll(safe, " ", "_")
	if safe == "" || safe == "." || safe == "/" {
		safe = "file"
	}
	return fmt.Sprintf("u/%s/%s/%s", userID, uuid.New(), safe)
}

// Initiate memvalidasi upload terhadap aturan purpose, membuat record, dan menyiapkan
// strategi upload (single-PUT vs multipart).
func (s *Service) Initiate(ctx context.Context, userID uuid.UUID, filename, contentType, purpose string, size int64) (*InitiateResult, error) {
	if s.s3 == nil {
		return nil, ErrStorageDisabled
	}
	if err := checkPurpose(purpose, contentType, size); err != nil {
		return nil, err
	}

	bucket := s.cfg.Bucket
	key := buildObjectKey(userID, filename)
	file := &repository.File{
		UserID:      userID,
		Bucket:      bucket,
		ObjectKey:   key,
		Filename:    filename,
		ContentType: contentType,
		Purpose:     purpose,
		Size:        size,
		Status:      repository.StatusPending,
	}

	result := &InitiateResult{ChunkSize: ChunkSize, Bucket: bucket, Key: key}

	if size <= ChunkSize {
		// File kecil: satu presigned PUT. Content-Length dan Content-Type ikut
		// ditandatangani, sehingga storage menolak upload dengan ukuran lain.
		req, err := s.s3.Presign.PresignPutObject(ctx, &s3.PutObjectInput{
			Bucket:        aws.String(bucket),
			Key:           aws.String(key),
			ContentType:   aws.String(contentType),
			ContentLength: aws.Int64(size),
		}, s.presignExpiry())
		if err != nil {
			return nil, err
		}
		result.Strategy = "single"
		result.PutURL = req.URL
	} else {
		// File besar: multipart upload.
		out, err := s.s3.Client.CreateMultipartUpload(ctx, &s3.CreateMultipartUploadInput{
			Bucket:      aws.String(bucket),
			Key:         aws.String(key),
			ContentType: aws.String(contentType),
		})
		if err != nil {
			return nil, err
		}
		file.S3UploadID = aws.ToString(out.UploadId)
		result.Strategy = "multipart"
		// The multipart upload exists in storage now: save its record even if the
		// request's deadline passes, so the cleanup job can find and abort it.
		var cancel context.CancelFunc
		ctx, cancel = common.Detach(ctx)
		defer cancel()
	}

	if err := s.repo.Create(ctx, file); err != nil {
		return nil, err
	}
	result.ID = file.ID
	return result, nil
}

// SignParts menghasilkan presigned URL untuk sekumpulan part. Dipanggil ulang saat
// client perlu URL baru (retry / URL kadaluarsa) tanpa mengulang upload dari awal.
// Setiap URL mengikat Content-Length part tersebut. Satu request menandatangani
// paling banyak sebanyak jumlah part upload itu, supaya daftar yang panjang tidak
// menghabiskan CPU dan memori API.
func (s *Service) SignParts(ctx context.Context, id, userID uuid.UUID, partNumbers []int32) ([]SignedPart, error) {
	if s.s3 == nil {
		return nil, ErrStorageDisabled
	}
	file, err := s.repo.FindByIDAndUser(ctx, id, userID)
	if err != nil {
		return nil, err
	}
	if file.S3UploadID == "" {
		return nil, ErrNotMultipart
	}
	if file.Status != repository.StatusPending {
		return nil, ErrUploadNotPending
	}
	n := partCount(file.Size)
	if len(partNumbers) > int(n) {
		return nil, invalid("at most %d part numbers per request, got %d", n, len(partNumbers))
	}
	for _, pn := range partNumbers {
		if pn < 1 || pn > n {
			return nil, invalid("part number %d is out of range 1-%d", pn, n)
		}
	}

	signed := make([]SignedPart, 0, len(partNumbers))
	for _, pn := range partNumbers {
		req, err := s.s3.Presign.PresignUploadPart(ctx, &s3.UploadPartInput{
			Bucket:        aws.String(file.Bucket),
			Key:           aws.String(file.ObjectKey),
			UploadId:      aws.String(file.S3UploadID),
			PartNumber:    aws.Int32(pn),
			ContentLength: aws.Int64(partSize(file.Size, pn)),
		}, s.presignExpiry())
		if err != nil {
			return nil, err
		}
		signed = append(signed, SignedPart{PartNumber: pn, URL: req.URL})
	}
	return signed, nil
}

// Complete menyelesaikan upload: menggabungkan part (multipart), memastikan objek ada
// dengan ukuran yang dideklarasikan, lalu menandai record completed. Kalau objek belum
// ada, dijawab 400 dan upload tetap pending (presigned URL masih bisa dipakai; job
// pembersih menghapusnya setelah 24 jam). Kalau ukurannya berbeda, atau content
// type-nya tidak diizinkan untuk purpose upload itu, objek dihapus, record ditandai
// failed, dan dijawab 400 (lihat fail).
func (s *Service) Complete(ctx context.Context, id, userID uuid.UUID, parts []CompletedPart) (*repository.File, error) {
	if s.s3 == nil {
		return nil, ErrStorageDisabled
	}
	file, err := s.repo.FindByIDAndUser(ctx, id, userID)
	if err != nil {
		return nil, err
	}
	if file.Status != repository.StatusPending {
		return nil, ErrUploadNotPending
	}
	if file.S3UploadID != "" {
		if err := checkCompletedParts(parts, partCount(file.Size)); err != nil {
			return nil, err
		}
		// Part harus terurut menaik saat complete.
		sort.Slice(parts, func(i, j int) bool { return parts[i].PartNumber < parts[j].PartNumber })
		completed := make([]s3types.CompletedPart, 0, len(parts))
		for _, p := range parts {
			completed = append(completed, s3types.CompletedPart{
				ETag:       aws.String(p.ETag),
				PartNumber: aws.Int32(p.PartNumber),
			})
		}
		// Once storage assembles the object the upload ID is spent, so this call and
		// the steps after it finish even if the request's deadline passes; otherwise
		// the record would stay pending for an object that exists.
		var cancel context.CancelFunc
		ctx, cancel = common.Detach(ctx)
		defer cancel()
		if _, err := s.s3.Client.CompleteMultipartUpload(ctx, &s3.CompleteMultipartUploadInput{
			Bucket:          aws.String(file.Bucket),
			Key:             aws.String(file.ObjectKey),
			UploadId:        aws.String(file.S3UploadID),
			MultipartUpload: &s3types.CompletedMultipartUpload{Parts: completed},
		}); err != nil {
			switch code := s3ErrorCode(err); code {
			case "InvalidPart", "InvalidPartOrder", "EntityTooSmall":
				// ETag salah atau part belum ter-upload: client bisa memperbaiki lalu mencoba lagi.
				return nil, invalid("storage rejected the parts: %s", code)
			case "NoSuchUpload":
				// An earlier complete already assembled the object and spent the upload
				// ID, but the record stayed pending (that request failed afterwards, or
				// runs alongside this one). Check the object below like any other.
			default:
				return nil, err
			}
		}
	}

	head, err := s.s3.Client.HeadObject(ctx, &s3.HeadObjectInput{
		Bucket: aws.String(file.Bucket),
		Key:    aws.String(file.ObjectKey),
	})
	if isS3NotFound(err) {
		return nil, invalid("the object was not uploaded yet")
	}
	if err != nil {
		return nil, err
	}
	if aws.ToInt64(head.ContentLength) != file.Size {
		return nil, s.fail(ctx, file, invalid("uploaded size %d bytes does not match the declared size %d bytes", aws.ToInt64(head.ContentLength), file.Size))
	}
	// Storage yang tidak menegakkan Content-Type bertanda tangan bisa menyimpan tipe
	// lain, yang lalu dipakai saat download: cek lagi seperti di Initiate.
	if ct := aws.ToString(head.ContentType); ct != "" {
		if err := checkPurpose(file.Purpose, ct, file.Size); err != nil {
			return nil, s.fail(ctx, file, err)
		}
		file.ContentType = ct
	}
	file.Status = repository.StatusCompleted
	// Bersyarat status pending: dari dua complete serentak hanya satu yang menang.
	ok, err := s.repo.CompleteIfPending(ctx, file)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, ErrUploadNotPending
	}
	return file, nil
}

// fail menghapus objek upload yang tidak bisa diselesaikan, menandai upload failed,
// lalu mengembalikan reason. Keduanya tetap selesai walau batas waktu request lewat.
// Bila storage gagal menghapus objeknya, error-nya dikembalikan dan upload tetap
// pending, sehingga complete berikutnya atau job pembersih bisa mencoba lagi. Upload
// yang sementara itu sudah diproses request lain tidak ditandai failed
// (ErrUploadNotPending).
func (s *Service) fail(ctx context.Context, file *repository.File, reason error) error {
	ctx, cancel := common.Detach(ctx)
	defer cancel()
	if err := s.removeObject(ctx, file, false); err != nil {
		return err
	}
	failed, err := s.repo.MarkFailedIfPending(ctx, file.ID)
	if err != nil {
		return err
	}
	if !failed {
		return ErrUploadNotPending
	}
	return reason
}

// Abort membatalkan upload yang belum selesai atau menghapus objek yang sudah ada,
// lalu soft-delete record. Bila storage gagal menghapus objeknya, error dikembalikan
// dan record tetap ada, sehingga client bisa mencoba lagi dan objeknya tidak yatim.
func (s *Service) Abort(ctx context.Context, id, userID uuid.UUID) error {
	if s.s3 == nil {
		return ErrStorageDisabled
	}
	file, err := s.repo.FindByIDAndUser(ctx, id, userID)
	if err != nil {
		return err
	}
	// Removing the object and deleting the record belong together: finish both even
	// if the request's deadline passes.
	ctx, cancel := common.Detach(ctx)
	defer cancel()
	if err := s.removeObject(ctx, file, file.S3UploadID != "" && file.Status == repository.StatusPending); err != nil {
		return err
	}
	return s.repo.Delete(ctx, file)
}

// removeObject membatalkan multipart yang belum selesai (abortMultipart) atau menghapus
// objeknya. Objek atau upload yang sudah tidak ada tidak dianggap error.
func (s *Service) removeObject(ctx context.Context, file *repository.File, abortMultipart bool) error {
	if abortMultipart {
		_, err := s.s3.Client.AbortMultipartUpload(ctx, &s3.AbortMultipartUploadInput{
			Bucket:   aws.String(file.Bucket),
			Key:      aws.String(file.ObjectKey),
			UploadId: aws.String(file.S3UploadID),
		})
		if !isS3NotFound(err) {
			return err
		}
		// The upload is gone, but an earlier complete may have assembled the object
		// while the record stayed pending (see Complete): delete the key as well.
	}
	_, err := s.s3.Client.DeleteObject(ctx, &s3.DeleteObjectInput{
		Bucket: aws.String(file.Bucket),
		Key:    aws.String(file.ObjectKey),
	})
	if err != nil && !isS3NotFound(err) {
		return err
	}
	return nil
}

// DownloadURL menghasilkan presigned GET URL (bucket private).
func (s *Service) DownloadURL(ctx context.Context, id, userID uuid.UUID) (string, *repository.File, error) {
	if s.s3 == nil {
		return "", nil, ErrStorageDisabled
	}
	file, err := s.repo.FindByIDAndUser(ctx, id, userID)
	if err != nil {
		return "", nil, err
	}
	req, err := s.s3.Presign.PresignGetObject(ctx, &s3.GetObjectInput{
		Bucket: aws.String(file.Bucket),
		Key:    aws.String(file.ObjectKey),
	}, s.presignExpiry())
	if err != nil {
		return "", nil, err
	}
	return req.URL, file, nil
}

// ListQuery mengembalikan query dasar untuk paginate file milik user.
func (s *Service) ListQuery(userID uuid.UUID) *gorm.DB {
	return s.repo.BaseQueryByUser(userID)
}

// s3ErrorCode mengembalikan kode error API S3 (mis. "InvalidPart"), atau "" bila bukan error API.
func s3ErrorCode(err error) string {
	var apiErr interface{ ErrorCode() string }
	if errors.As(err, &apiErr) {
		return apiErr.ErrorCode()
	}
	return ""
}

// isS3NotFound reports whether storage answered that the object or upload does not
// exist. Besides the known codes, any 404 counts: some stores send another code or
// none, and a delete that keeps failing would keep its record forever. A missing
// bucket does not count: it usually means a misconfigured store whose objects still
// exist, so their records must stay.
func isS3NotFound(err error) bool {
	var notFound *s3types.NotFound
	if errors.As(err, &notFound) {
		return true
	}
	switch s3ErrorCode(err) {
	case "NotFound", "NoSuchKey", "NoSuchUpload":
		return true
	case "NoSuchBucket":
		return false
	}
	var respErr interface{ HTTPStatusCode() int }
	return errors.As(err, &respErr) && respErr.HTTPStatusCode() == http.StatusNotFound
}
