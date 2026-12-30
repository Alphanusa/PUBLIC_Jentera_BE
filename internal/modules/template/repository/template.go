package repository

import (
	"context"
	"template/internal/common"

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

// Template adalah model contoh untuk mendemonstrasikan pola modul (controller/service/repository).
type Template struct {
	common.BaseModel
	Value string `gorm:"type:varchar(100)" json:"value"`
}

// TableName menempatkan tabel di schema Postgres milik modul template.
func (Template) TableName() string {
	return "template.templates"
}

// Create menyimpan template baru.
func (r *Repository) Create(ctx context.Context, template *Template) error {
	return r.db.WithContext(ctx).Create(template).Error
}

// FindByID mengembalikan template berdasarkan id.
func (r *Repository) FindByID(ctx context.Context, id uuid.UUID) (*Template, error) {
	var template Template
	if err := r.db.WithContext(ctx).Where("id = ?", id).First(&template).Error; err != nil {
		return nil, err
	}
	return &template, nil
}

// Update menulis kolom yang boleh diubah client, yaitu kolom yang disebut di
// Select di bawah (tambahkan kolom baru di sana), ke baris aktif dengan id
// template. Bila template sudah dihapus sementara itu, hasilnya
// gorm.ErrRecordNotFound (404). Jangan pakai Save: bila UPDATE-nya tidak menemukan
// baris, Save meng-insert seluruh baris lagi, sehingga template yang dihapus hidup
// kembali.
func (r *Repository) Update(ctx context.Context, template *Template) error {
	result := r.db.WithContext(ctx).Model(template).Select("value").Updates(template)
	if result.Error == nil && result.RowsAffected == 0 {
		return gorm.ErrRecordNotFound
	}
	return result.Error
}

// Delete menghapus template.
func (r *Repository) Delete(ctx context.Context, template *Template) error {
	return r.db.WithContext(ctx).Delete(template).Error
}

// BaseQuery mengembalikan query dasar untuk listing/paginate templates.
func (r *Repository) BaseQuery() *gorm.DB {
	return r.db.Model(&Template{})
}
