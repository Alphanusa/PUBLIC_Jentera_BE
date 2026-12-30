package repository

import (
	"context"
	"errors"
	"fmt"
	"template/internal/common"

	"strings"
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

// User adalah model GORM untuk tabel users (schema modul user).
type User struct {
	common.BaseModel
	Email    string `gorm:"type:varchar(100)" json:"email"` // unik per user aktif, lihat index users_email_active_key di migrasi create_users_table
	Password string `gorm:"type:varchar(255)" json:"-"`
	Name     string `gorm:"type:varchar(100)" json:"name"`
	// EmailVerifiedAt is nil until the user opens the link sent to their email;
	// login refuses them meanwhile.
	EmailVerifiedAt *time.Time `json:"email_verified_at"`
}

// TableName menempatkan tabel di schema Postgres milik modul user.
// GORM otomatis meng-quote tiap segmen menjadi "user"."users".
func (User) TableName() string {
	return "user.users"
}

// BeforeSave menormalkan email di setiap jalur tulis (create, update, register).
func (user *User) BeforeSave(tx *gorm.DB) (err error) {
	user.Email = NormalizeEmail(user.Email)
	return
}

// NormalizeEmail membuang spasi di tepi dan mengubah email ke huruf kecil, sehingga
// Budi@x.com dan budi@x.com dianggap email yang sama.
func NormalizeEmail(email string) string {
	return strings.ToLower(strings.TrimSpace(email))
}

// Create menyimpan user baru beserta keanggotaannya di groupIDs
// (auth.user_groups, milik modul auth) dalam satu transaksi, supaya user tidak
// pernah tersimpan tanpa grup: bila salah satu gagal, tidak ada yang tersimpan,
// dan email-nya tetap bisa dipakai saat request diulang.
func (r *Repository) Create(ctx context.Context, user *User, groupIDs []uuid.UUID) error {
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Create(user).Error; err != nil {
			return err
		}
		for _, id := range groupIDs {
			// A group given twice is joined once.
			if err := tx.Exec("INSERT INTO auth.user_groups (user_id, group_id) VALUES (?, ?) ON CONFLICT DO NOTHING", user.ID, id).Error; err != nil {
				return err
			}
		}
		return nil
	})
}

// FindByEmail mengembalikan user berdasarkan email, tanpa membedakan huruf besar-kecil.
func (r *Repository) FindByEmail(ctx context.Context, email string) (*User, error) {
	var user User
	if err := r.db.WithContext(ctx).Where("lower(email) = ?", NormalizeEmail(email)).First(&user).Error; err != nil {
		return nil, err
	}
	return &user, nil
}

// FindByID mengembalikan user berdasarkan id.
func (r *Repository) FindByID(ctx context.Context, id uuid.UUID) (*User, error) {
	var user User
	if err := r.db.WithContext(ctx).Where("id = ?", id).First(&user).Error; err != nil {
		return nil, err
	}
	return &user, nil
}

// Update menulis kolom columns milik user (nama kolom database, mis. "name" atau
// "password") dan membiarkan kolom lain: request lain mungkin sudah mengubahnya
// sejak user dibaca, mis. mengonfirmasi email baru. Bila user sudah dihapus
// sementara itu, hasilnya gorm.ErrRecordNotFound; berbeda dengan Save, yang akan
// meng-insert barisnya lagi, user yang sudah dihapus tidak hidup kembali.
func (r *Repository) Update(ctx context.Context, user *User, columns ...string) error {
	return updateColumns(r.db.WithContext(ctx), user, columns)
}

// UpdateNewEmail adalah Update untuk user yang emailnya berganti (columns memuat
// "email"). Dalam transaksi yang sama ia menghapus token link email milik user itu
// (auth.email_tokens, milik modul auth), supaya link yang dikirim ke alamat lama
// tidak berlaku lagi, juga bila alamat itu kembali dipakai user ini (A -> B -> A).
func (r *Repository) UpdateNewEmail(ctx context.Context, user *User, columns ...string) error {
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := updateColumns(tx, user, columns); err != nil {
			return err
		}
		return tx.Exec(`DELETE FROM auth.email_tokens WHERE user_id = ?`, user.ID).Error
	})
}

// updatableColumns adalah kolom yang boleh ditulis Update dan UpdateNewEmail. GORM
// diam-diam melewati nama kolom yang salah ketik; daftar ini mengubahnya jadi error.
var updatableColumns = map[string]bool{"name": true, "email": true, "password": true, "email_verified_at": true}

// updateColumns menulis kolom columns milik user (setelah BeforeSave, beserta
// updated_at) ke baris aktif dengan id user, dan mengembalikan gorm.ErrRecordNotFound
// bila baris itu tidak ada. Daftar kolom yang kosong adalah error, karena Select
// tanpa kolom akan menulis setiap field yang tidak kosong; begitu juga kolom di luar
// updatableColumns.
func updateColumns(db *gorm.DB, user *User, columns []string) error {
	if len(columns) == 0 {
		return errors.New("update user: no columns given")
	}
	for _, column := range columns {
		if !updatableColumns[column] {
			return fmt.Errorf("update user: column %q cannot be updated", column)
		}
	}
	result := db.Model(user).Select(columns).Updates(user)
	if result.Error == nil && result.RowsAffected == 0 {
		return gorm.ErrRecordNotFound
	}
	return result.Error
}

// Delete menghapus user (soft delete via common.BaseModel). Bila user sudah
// dihapus sementara itu, mis. oleh request lain yang menghapus user yang sama,
// hasilnya gorm.ErrRecordNotFound, sehingga penghapusan hanya dicatat sekali.
func (r *Repository) Delete(ctx context.Context, user *User) error {
	result := r.db.WithContext(ctx).Delete(user)
	if result.Error == nil && result.RowsAffected == 0 {
		return gorm.ErrRecordNotFound
	}
	return result.Error
}

// BaseQuery mengembalikan query dasar untuk listing/paginate users.
func (r *Repository) BaseQuery() *gorm.DB {
	return r.db.Model(&User{})
}
