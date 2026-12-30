package common

import (
	"testing"

	"github.com/google/uuid"
)

func TestBaseModelBeforeCreate(t *testing.T) {
	var row struct{ BaseModel }
	if err := row.BeforeCreate(nil); err != nil {
		t.Fatal(err)
	}
	if row.ID.Version() != 7 {
		t.Errorf("new id %s is version %d, want 7", row.ID, row.ID.Version())
	}

	set := uuid.New()
	row.ID = set
	if err := row.BeforeCreate(nil); err != nil || row.ID != set {
		t.Errorf("an id that is already set was replaced: %s -> %s", set, row.ID)
	}
}
