package pgtest

import (
	"errors"
	"testing"

	"github.com/google/uuid"
	"gorm.io/gorm"
)

func TestEachTestRollsBack(t *testing.T) {
	email := "pgtest-" + uuid.NewString() + "@example.com"
	t.Run("insert", func(t *testing.T) {
		insert := `INSERT INTO "user".users (email, password, name) VALUES (?, '', 'pgtest')`
		if err := DB(t).Exec(insert, email).Error; err != nil {
			t.Fatal(err)
		}
	})

	var n int64
	if err := DB(t).Raw(`SELECT count(*) FROM "user".users WHERE email = ?`, email).Scan(&n).Error; err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Errorf("the row of the finished test is still there (%d rows), want it rolled back", n)
	}
}

func TestFailedSavepointKeepsTheTransaction(t *testing.T) {
	db := DB(t)
	insert := `INSERT INTO "user".users (email, password, name) VALUES (?, '', 'pgtest')`
	email := "pgtest-" + uuid.NewString() + "@example.com"
	if err := db.Exec(insert, email).Error; err != nil {
		t.Fatal(err)
	}

	err := db.Transaction(func(tx *gorm.DB) error { return tx.Exec(insert, email).Error })
	if !errors.Is(err, gorm.ErrDuplicatedKey) {
		t.Fatalf("second insert of %s: %v, want gorm.ErrDuplicatedKey", email, err)
	}
	var n int64
	if err := db.Raw(`SELECT count(*) FROM "user".users WHERE email = ?`, email).Scan(&n).Error; err != nil {
		t.Fatalf("query after the failed savepoint: %v", err)
	}
	if n != 1 {
		t.Errorf("%d rows, want the first insert only", n)
	}
}

func TestOneTransactionPerTest(t *testing.T) {
	email := "pgtest-" + uuid.NewString() + "@example.com"
	insert := `INSERT INTO "user".users (email, password, name) VALUES (?, '', 'pgtest')`
	if err := DB(t).Exec(insert, email).Error; err != nil {
		t.Fatal(err)
	}
	var n int64
	if err := DB(t).Raw(`SELECT count(*) FROM "user".users WHERE email = ?`, email).Scan(&n).Error; err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Errorf("a second DB(t) sees %d rows of the first, want the same transaction", n)
	}
}

func TestOpenRefusesOtherDatabases(t *testing.T) {
	for _, dsn := range []string{
		"postgres://postgres@localhost:5432/template_backend?sslmode=disable",
		"host=localhost dbname=template_test",
	} {
		if _, err := open(dsn); err == nil {
			t.Errorf("open(%q) succeeded, want a refusal before connecting", dsn)
		}
	}
}
