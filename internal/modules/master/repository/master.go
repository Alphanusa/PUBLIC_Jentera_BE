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

// MasterCategory adalah kategori data master (mis. agency, room, building).
type MasterCategory string

// Master adalah tabel lookup/enumerasi yang dikelompokkan per kategori.
type Master struct {
	common.BaseModel
	Value    string         `gorm:"type:varchar(100)" json:"value"`
	Category MasterCategory `gorm:"type:varchar(100);index" json:"category"`
}

// TableName menempatkan tabel di schema Postgres milik modul master.
func (Master) TableName() string {
	return "master.masters"
}

// Create menyimpan master baru.
func (r *Repository) Create(ctx context.Context, master *Master) error {
	return r.db.WithContext(ctx).Create(master).Error
}

// FindByCategory mengembalikan seluruh master pada satu kategori, urut menurut
// value; id memutus seri. Tanpa ORDER BY, urutannya bergantung pada cara Postgres
// membaca tabel dan bisa berubah setelah update atau vacuum.
func (r *Repository) FindByCategory(ctx context.Context, category MasterCategory) ([]Master, error) {
	var masters []Master
	if err := r.db.WithContext(ctx).Where("category = ?", category).Order("value").Order("id").Find(&masters).Error; err != nil {
		return nil, err
	}
	return masters, nil
}

// FindByIDAndCategory mengembalikan satu master berdasarkan id dan kategori.
func (r *Repository) FindByIDAndCategory(ctx context.Context, id uuid.UUID, category MasterCategory) (*Master, error) {
	var master Master
	if err := r.db.WithContext(ctx).Where("id = ? AND category = ?", id, category).First(&master).Error; err != nil {
		return nil, err
	}
	return &master, nil
}

// UpdateValue memperbarui kolom value sebuah master.
func (r *Repository) UpdateValue(ctx context.Context, master *Master, value string) error {
	return r.db.WithContext(ctx).Model(master).Update("value", value).Error
}

// Delete menghapus master.
func (r *Repository) Delete(ctx context.Context, master *Master) error {
	return r.db.WithContext(ctx).Delete(master).Error
}
