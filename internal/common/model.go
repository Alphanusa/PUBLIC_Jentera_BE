package common

import (
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"
)

// BaseModel replaces gorm.Model in every table that soft-deletes: a UUID primary
// key, the two timestamps, and deleted_at, which is never sent to clients.
// JSON keys are snake_case, like every other key in the API.
type BaseModel struct {
	ID        uuid.UUID      `gorm:"type:uuid;primaryKey;default:gen_random_uuid()" json:"id"`
	CreatedAt time.Time      `json:"created_at"`
	UpdatedAt time.Time      `json:"updated_at"`
	DeletedAt gorm.DeletedAt `gorm:"index" json:"-"`
}

// BeforeCreate gives a new row a UUIDv7 id unless one is set already. UUIDv7 starts
// with the creation time, so new rows land at the end of the primary key index and
// ids sort in creation order. The column default (gen_random_uuid) only applies to
// rows inserted with plain SQL.
func (m *BaseModel) BeforeCreate(*gorm.DB) error {
	if m.ID != uuid.Nil {
		return nil
	}
	id, err := uuid.NewV7()
	if err != nil {
		return err
	}
	m.ID = id
	return nil
}
