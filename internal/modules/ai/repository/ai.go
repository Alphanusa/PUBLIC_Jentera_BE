package repository

import (
	"context"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/alphanusa/public_jentera_be/core"
	"github.com/alphanusa/public_jentera_be/core/ai"
	"github.com/alphanusa/public_jentera_be/internal/common"
	"github.com/alphanusa/public_jentera_be/internal/common/types"
)

// Repository runs this module's queries on the given database connection.
type Repository struct{ db *gorm.DB }

// New creates a Repository on the database connection db.
func New(db *gorm.DB) *Repository { return &Repository{db: db} }

func (r *Repository) table(ctx context.Context, name string) *gorm.DB {
	return r.db.WithContext(ctx).Table("ai." + name)
}

func (r *Repository) Accounts(ctx context.Context) ([]ai.AccountRecord, error) {
	rows := []ai.AccountRecord{}
	return rows, r.table(ctx, "accounts").Order("provider, lower(label), id").Find(&rows).Error
}

func (r *Repository) Account(ctx context.Context, id uuid.UUID) (*ai.AccountRecord, error) {
	var row ai.AccountRecord
	return &row, common.StoreError(r.table(ctx, "accounts").Where("id = ?", id).Take(&row).Error)
}

func (r *Repository) CreateAccount(ctx context.Context, a *ai.AccountRecord) error {
	return common.StoreError(r.table(ctx, "accounts").Create(a).Error)
}

func (r *Repository) UpdateAccount(ctx context.Context, a *ai.AccountRecord, columns ...string) error {
	return common.StoreError(r.table(ctx, "accounts").Where("id = ?", a.ID).Select(columns).Updates(a).Error)
}

// lockAccount makes others that lock the account wait until tx ends.
func lockAccount(tx *gorm.DB, id uuid.UUID) (max int, err error) {
	// An update instead of FOR UPDATE, which SQLite does not know.
	result := tx.Exec("UPDATE ai.accounts SET max_sessions = max_sessions WHERE id = ?", id)
	if result.Error == nil && result.RowsAffected == 0 {
		return 0, core.ErrNotFound
	}
	if result.Error != nil {
		return 0, result.Error
	}
	err = tx.Raw("SELECT max_sessions FROM ai.accounts WHERE id = ?", id).Row().Scan(&max)
	return max, err
}

func activeRuns(tx *gorm.DB, accountID uuid.UUID) (n int, err error) {
	err = tx.Raw("SELECT count(*) FROM ai.runs WHERE account_id = ? AND ended_at IS NULL", accountID).Row().Scan(&n)
	return n, err
}

func (r *Repository) DeleteAccount(ctx context.Context, id uuid.UUID) error {
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if _, err := lockAccount(tx, id); err != nil {
			return err
		}
		if n, err := activeRuns(tx, id); err != nil || n > 0 {
			if err == nil {
				err = ai.ErrInUse
			}
			return err
		}
		return tx.Exec("DELETE FROM ai.accounts WHERE id = ?", id).Error
	})
}

func (r *Repository) installs(ctx context.Context) *gorm.DB {
	return r.db.WithContext(ctx).Table("(?) AS installs", r.db.Table("ai.installs AS i").
		Select("i.*, v.name AS server_name, v.platform AS server_platform, v.username AS server_username").Joins("JOIN server.servers AS v ON v.id = i.server_id"))
}

func (r *Repository) Installs(ctx context.Context, accountID, serverID uuid.UUID) ([]ai.InstallRecord, error) {
	query := r.installs(ctx)
	if accountID != uuid.Nil {
		query = query.Where("account_id = ?", accountID)
	}
	if serverID != uuid.Nil {
		query = query.Where("server_id = ?", serverID)
	}
	rows := []ai.InstallRecord{}
	return rows, query.Order("server_name, position, account_id").Find(&rows).Error
}

func (r *Repository) Install(ctx context.Context, accountID, serverID uuid.UUID) (*ai.InstallRecord, error) {
	var row ai.InstallRecord
	return &row, common.StoreError(r.installs(ctx).Where("account_id = ? AND server_id = ?", accountID, serverID).Take(&row).Error)
}

func (r *Repository) SaveInstall(ctx context.Context, i *ai.InstallRecord, columns ...string) error {
	return r.table(ctx, "installs").Where("account_id = ? AND server_id = ?", i.AccountID, i.ServerID).Select(columns).Updates(i).Error
}

// enable puts an account on a server at a position. What was known of its login stays.
func enable(tx *gorm.DB, accountID, serverID uuid.UUID, position int, move bool) error {
	update := map[string]any{"enabled": true}
	if move {
		update["position"] = position
	}
	return tx.Table("ai.installs").Clauses(clause.OnConflict{Columns: []clause.Column{{Name: "account_id"}, {Name: "server_id"}}, DoUpdates: clause.Assignments(update)}).
		Create(&ai.InstallRecord{AccountID: accountID, ServerID: serverID, Enabled: true, Position: position, Status: ai.Unknown}).Error
}

func (r *Repository) SetServers(ctx context.Context, accountID uuid.UUID, serverIDs []uuid.UUID) error {
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if _, err := lockAccount(tx, accountID); err != nil {
			return err
		}
		if err := tx.Exec("UPDATE ai.installs SET enabled = ? WHERE account_id = ?", false, accountID).Error; err != nil {
			return err
		}
		for _, id := range serverIDs {
			var last int
			if err := tx.Raw("SELECT coalesce(max(position), 0) FROM ai.installs WHERE server_id = ?", id).Row().Scan(&last); err != nil {
				return err
			}
			if err := enable(tx, accountID, id, last+1, false); err != nil {
				return err
			}
		}
		return nil
	})
}

func (r *Repository) SetAccounts(ctx context.Context, serverID uuid.UUID, accountIDs []uuid.UUID) error {
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Exec("UPDATE ai.installs SET enabled = ? WHERE server_id = ?", false, serverID).Error; err != nil {
			return err
		}
		for i, id := range accountIDs {
			if err := enable(tx, id, serverID, i+1, true); err != nil {
				return err
			}
		}
		return nil
	})
}

func (r *Repository) Programs(ctx context.Context, serverID uuid.UUID) ([]ai.ProgramRecord, error) {
	rows := []ai.ProgramRecord{}
	return rows, r.table(ctx, "programs").Where("server_id = ?", serverID).Order("provider").Find(&rows).Error
}

func (r *Repository) SaveProgram(ctx context.Context, p *ai.ProgramRecord) error {
	columns := []string{"path", "version", "home", "checked_at"}
	if p.ModelsAt != nil {
		columns = append(columns, "models", "models_at")
	}
	return r.table(ctx, "programs").Clauses(clause.OnConflict{Columns: []clause.Column{{Name: "server_id"}, {Name: "provider"}}, DoUpdates: clause.AssignmentColumns(columns)}).Create(p).Error
}

func (r *Repository) StartRun(ctx context.Context, run *ai.RunRecord) error {
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		most, err := lockAccount(tx, run.AccountID)
		if err != nil {
			return err
		}
		n, err := activeRuns(tx, run.AccountID)
		if err != nil {
			return err
		}
		if n >= most {
			return ai.ErrFull
		}
		return tx.Table("ai.runs").Create(run).Error
	})
}

func (r *Repository) UpdateRun(ctx context.Context, run *ai.RunRecord, columns ...string) error {
	return r.table(ctx, "runs").Where("id = ?", run.ID).Select(columns).Updates(run).Error
}

func (r *Repository) DeleteRun(ctx context.Context, id uuid.UUID) error {
	return r.db.WithContext(ctx).Exec("DELETE FROM ai.runs WHERE id = ?", id).Error
}

func (r *Repository) runs(ctx context.Context, filter ai.RunFilter) *gorm.DB {
	query := r.db.WithContext(ctx).Table("(?) AS runs", r.db.Table("ai.runs AS r").
		Select("r.*, r.started_at AS created_at, t.status AS session_status, l.id AS leader_id, l.connection_id AS leader_connection_id").
		Joins("LEFT JOIN terminal.sessions AS t ON t.id = r.session_id").Joins("LEFT JOIN connection.chats AS l ON l.id = COALESCE(t.chat_id, r.chat_id)"))
	if filter.AccountID != uuid.Nil {
		query = query.Where("account_id = ?", filter.AccountID)
	}
	if filter.ServerID != uuid.Nil {
		query = query.Where("server_id = ?", filter.ServerID)
	}
	if filter.Active != nil && *filter.Active {
		query = query.Where("ended_at IS NULL")
	} else if filter.Active != nil {
		query = query.Where("ended_at IS NOT NULL")
	}
	if filter.SessionIDs != nil {
		query = query.Where("session_id IN ?", filter.SessionIDs)
	}
	if filter.TaskIDs != nil {
		query = query.Where("task_id IN ?", filter.TaskIDs)
	}
	if filter.LeaderID != uuid.Nil {
		query = query.Where("leader_id = ?", filter.LeaderID)
	}
	if !filter.StateSince.IsZero() {
		query = query.Where("state_at >= ?", filter.StateSince)
	}
	if filter.MCPToken != nil {
		query = query.Where("mcp_token_hash = ?", filter.MCPToken)
	}
	return query
}

func (r *Repository) Run(ctx context.Context, id uuid.UUID) (*ai.RunRecord, error) {
	var row ai.RunRecord
	return &row, common.StoreError(r.runs(ctx, ai.RunFilter{}).Where("id = ?", id).Take(&row).Error)
}

func (r *Repository) Runs(ctx context.Context, filter ai.RunFilter, limit int) ([]ai.RunRecord, error) {
	rows := []ai.RunRecord{}
	return rows, r.runs(ctx, filter).Order("started_at DESC, id DESC").Limit(limit).Find(&rows).Error
}

// Page lists the runs whose terminal was opened, newest first.
func (r *Repository) Page(ctx context.Context, filter ai.RunFilter, params types.PaginationQueryInterface) (common.Page[ai.RunRecord], error) {
	return common.Paginate[ai.RunRecord](ctx, r.runs(ctx, filter).Where("session_id IS NOT NULL"), params)
}

// Usage returns what the runs that were measured since then used.
func (r *Repository) Usage(ctx context.Context, since time.Time) ([]ai.RunRecord, error) {
	rows := []ai.RunRecord{}
	return rows, r.table(ctx, "runs").Select("account_id", "input_tokens", "output_tokens", "cached_tokens", "cost_usd", "measured_at").Where("measured_at >= ?", since).Find(&rows).Error
}
