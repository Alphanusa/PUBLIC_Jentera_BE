package repository

import (
	"context"
	"template/internal/common"

	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"
)

// Repository menjalankan query modul ini pada koneksi database yang diberikan.
type Repository struct {
	db *gorm.DB
}

// New membuat Repository di atas koneksi database db.
func New(db *gorm.DB) *Repository {
	return &Repository{db: db}
}

// Status lifecycle sebuah file upload.
const (
	StatusPending   = "pending"
	StatusCompleted = "completed"
	StatusFailed    = "failed"
)

// File adalah metadata sebuah objek yang di-upload ke object storage.
// Tabel berada di schema Postgres milik modul uploads. Timestamp ditulis eksplisit
// (bukan gorm.Model) agar JSON bersih camelCase dan S3UploadID bisa disembunyikan.
type File struct {
	common.BaseModel
	UserID      uuid.UUID `gorm:"type:uuid;not null;index" json:"user_id"`
	Bucket      string    `gorm:"type:varchar(255);not null" json:"bucket"`
	ObjectKey   string    `gorm:"type:text;not null;uniqueIndex" json:"object_key"`
	Filename    string    `gorm:"type:text;not null" json:"filename"`
	ContentType string    `gorm:"type:varchar(255)" json:"content_type"`
	Purpose     string    `gorm:"type:varchar(50);not null;default:document" json:"purpose"`
	Size        int64     `gorm:"not null;default:0" json:"size"`
	Status      string    `gorm:"type:varchar(20);not null;default:pending" json:"status"`
	S3UploadID  string    `gorm:"type:text" json:"-"`
}

// TableName menempatkan tabel di schema Postgres milik modul uploads.
func (File) TableName() string {
	return "uploads.files"
}

// Create menyimpan record file baru.
func (r *Repository) Create(ctx context.Context, file *File) error {
	return r.db.WithContext(ctx).Create(file).Error
}

// FindByID mengembalikan file berdasarkan id.
func (r *Repository) FindByID(ctx context.Context, id uuid.UUID) (*File, error) {
	var file File
	if err := r.db.WithContext(ctx).Where("id = ?", id).First(&file).Error; err != nil {
		return nil, err
	}
	return &file, nil
}

// FindByIDAndUser mengembalikan file milik user tertentu (otorisasi kepemilikan).
func (r *Repository) FindByIDAndUser(ctx context.Context, id, userID uuid.UUID) (*File, error) {
	var file File
	if err := r.db.WithContext(ctx).Where("id = ? AND user_id = ?", id, userID).First(&file).Error; err != nil {
		return nil, err
	}
	return &file, nil
}

// CompleteIfPending menyimpan status completed beserta ukuran dan content type, hanya
// bila record masih pending. Mengembalikan false bila sudah diproses request lain.
func (r *Repository) CompleteIfPending(ctx context.Context, file *File) (bool, error) {
	result := r.db.WithContext(ctx).Model(&File{}).
		Where("id = ? AND status = ?", file.ID, StatusPending).
		Updates(map[string]interface{}{"status": StatusCompleted, "size": file.Size, "content_type": file.ContentType})
	return result.RowsAffected == 1, result.Error
}

// MarkFailedIfPending menandai upload sebagai failed hanya bila masih pending.
// Mengembalikan false bila request lain (mis. complete) sudah mengubah statusnya.
func (r *Repository) MarkFailedIfPending(ctx context.Context, id uuid.UUID) (bool, error) {
	result := r.db.WithContext(ctx).Model(&File{}).Where("id = ? AND status = ?", id, StatusPending).Update("status", StatusFailed)
	return result.RowsAffected == 1, result.Error
}

// ClaimStale claims an upload for the cleanup job by marking it failed while it is
// still pending, deleted uploads included (see FindStalePending). It returns false
// when another request completed or failed the upload meanwhile. Complete uses
// MarkFailedIfPending instead, which leaves a deleted upload pending for the job.
func (r *Repository) ClaimStale(ctx context.Context, id uuid.UUID) (bool, error) {
	result := r.db.WithContext(ctx).Unscoped().Model(&File{}).Where("id = ? AND status = ?", id, StatusPending).Update("status", StatusFailed)
	return result.RowsAffected == 1, result.Error
}

// ReleaseStale puts an upload claimed by ClaimStale back to pending, deleted
// uploads included, so that the next round of the job tries again. The job never
// looks at a failed upload again.
func (r *Repository) ReleaseStale(ctx context.Context, id uuid.UUID) error {
	return r.db.WithContext(ctx).Unscoped().Model(&File{}).Where("id = ? AND status = ?", id, StatusFailed).Update("status", StatusPending).Error
}

// FindStalePending mengembalikan upload pending yang dibuat sebelum `before`,
// termasuk yang sudah dihapus: setelah DELETE, URL PUT upload itu masih berlaku
// sampai kadaluarsa, sehingga objek bisa muncul lagi tanpa record yang aktif.
func (r *Repository) FindStalePending(ctx context.Context, before time.Time, limit int) ([]File, error) {
	var files []File
	err := r.db.WithContext(ctx).Unscoped().Where("status = ? AND created_at < ?", StatusPending, before).
		Order("created_at").Limit(limit).Find(&files).Error
	return files, err
}

// FindOwnedByDeletedUsers returns up to limit uploads, oldest first, whose owner
// has been deleted. Deleted uploads are left out, so an upload removed once is not
// found again. "user".users belongs to the user module; the query reads it
// directly, as the auth module's queries do.
func (r *Repository) FindOwnedByDeletedUsers(ctx context.Context, limit int) ([]File, error) {
	var files []File
	err := r.db.WithContext(ctx).Where(`user_id IN (SELECT id FROM "user".users WHERE deleted_at IS NOT NULL)`).
		Order("created_at").Limit(limit).Find(&files).Error
	return files, err
}

// Delete melakukan soft delete pada file.
func (r *Repository) Delete(ctx context.Context, file *File) error {
	return r.db.WithContext(ctx).Delete(file).Error
}

// BaseQueryByUser mengembalikan query dasar untuk listing/paginate file milik user.
func (r *Repository) BaseQueryByUser(userID uuid.UUID) *gorm.DB {
	return r.db.Model(&File{}).Where("user_id = ?", userID)
}
