package repository

import (
	"context"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"

	"github.com/alphanusa/public_jentera_be/core"
	"github.com/alphanusa/public_jentera_be/core/connection"
	"github.com/alphanusa/public_jentera_be/internal/common"
)

// Repository runs this module's queries on the given database connection.
type Repository struct{ db *gorm.DB }

// New creates a Repository on the database connection db.
func New(db *gorm.DB) *Repository { return &Repository{db: db} }

// connections leaves out the revoked ones.
func (r *Repository) connections(ctx context.Context) *gorm.DB {
	return r.db.WithContext(ctx).Table("(?) AS connections", r.db.Table("connection.connections AS c").Select(`c.*,
		(SELECT count(*) FROM connection.chats AS h WHERE h.connection_id = c.id) AS chats,
		(SELECT count(*) FROM terminal.sessions AS s WHERE s.connection_id = c.id AND s.status <> 'ended') AS active_sessions`).
		Where("c.revoked_at IS NULL"))
}

func (r *Repository) Create(ctx context.Context, c *connection.Record) error {
	return common.StoreError(r.db.WithContext(ctx).Table("connection.connections").Create(c).Error)
}

func (r *Repository) Find(ctx context.Context, id uuid.UUID) (*connection.Record, error) {
	var row connection.Record
	return &row, common.StoreError(r.connections(ctx).Where("id = ?", id).Take(&row).Error)
}

func (r *Repository) List(ctx context.Context, owner *uuid.UUID) ([]connection.Record, error) {
	query := r.connections(ctx)
	if owner != nil {
		query = query.Where("owner_id = ?", *owner)
	}
	var rows []connection.Record
	err := query.Order("coalesce(last_used_at, created_at) DESC").Find(&rows).Error
	return rows, err
}

func (r *Repository) Update(ctx context.Context, c *connection.Record, columns ...string) error {
	return r.db.WithContext(ctx).Table("connection.connections").Where("id = ?", c.ID).Select(columns).Updates(c).Error
}

func (r *Repository) Extend(ctx context.Context, id uuid.UUID, change func(*connection.Access)) error {
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		// An update instead of FOR UPDATE, which SQLite does not know.
		var row connection.Record
		err := tx.Raw("UPDATE connection.connections SET access = access WHERE id = ? AND revoked_at IS NULL RETURNING *", id).Take(&row).Error
		if err != nil {
			return common.StoreError(err)
		}
		change(&row.Access)
		return tx.Table("connection.connections").Where("id = ?", id).Select("access").Updates(&row).Error
	})
}

func (r *Repository) Revoke(ctx context.Context, id uuid.UUID, at time.Time) (bool, error) {
	result := r.db.WithContext(ctx).Exec("UPDATE connection.connections SET revoked_at = ? WHERE id = ? AND revoked_at IS NULL", at, id)
	return result.RowsAffected == 1, result.Error
}

func (r *Repository) Used(ctx context.Context, id uuid.UUID, at time.Time) error {
	return r.db.WithContext(ctx).Exec("UPDATE connection.connections SET last_used_at = ? WHERE id = ?", at, id).Error
}

func (r *Repository) chats(ctx context.Context) *gorm.DB {
	return r.db.WithContext(ctx).Table("(?) AS chats", r.db.Table("connection.chats AS h").Select(`h.*, c.label AS connection_label, c.app_name, c.app_host,
		p.name AS project_name, p.original_name AS project_original, p.refs AS project_refs, (SELECT count(*) FROM terminal.sessions AS s WHERE s.chat_id = h.id AND s.status <> 'ended') AS active_sessions`).
		Joins("JOIN connection.connections AS c ON c.id = h.connection_id").Joins("LEFT JOIN connection.projects AS p ON p.id = h.project_id"))
}

func (r *Repository) SaveChat(ctx context.Context, chat *connection.ChatRecord) error {
	return r.db.WithContext(ctx).Raw(`INSERT INTO connection.chats
		(id, connection_id, project_id, original_label, original_project, label, summary, created_at, last_active_at)
		VALUES (?, ?, ?, ?, ?, ?, '', ?, ?)
		ON CONFLICT (connection_id, original_project, original_label) DO UPDATE SET last_active_at = excluded.last_active_at
		RETURNING id, project_id, label, summary, created_at`, chat.ID, chat.ConnectionID, chat.ProjectID, chat.OriginalLabel, chat.OriginalProject,
		chat.Label, chat.CreatedAt, chat.LastActiveAt).Row().Scan(&chat.ID, &chat.ProjectID, &chat.Label, &chat.Summary, &chat.CreatedAt)
}

func (r *Repository) FindChat(ctx context.Context, id uuid.UUID) (*connection.ChatRecord, error) {
	var row connection.ChatRecord
	return &row, common.StoreError(r.chats(ctx).Where("id = ?", id).Take(&row).Error)
}

func (r *Repository) Chats(ctx context.Context, filter connection.ChatFilter) ([]connection.ChatRecord, error) {
	query := r.chats(ctx)
	if filter.ConnectionID != uuid.Nil {
		query = query.Where("connection_id = ?", filter.ConnectionID)
	}
	var rows []connection.ChatRecord
	err := query.Order("last_active_at DESC").Find(&rows).Error
	return rows, err
}

func (r *Repository) UpdateChat(ctx context.Context, chat *connection.ChatRecord, columns ...string) error {
	return common.StoreError(r.db.WithContext(ctx).Table("connection.chats").Where("id = ?", chat.ID).Select(columns).Updates(chat).Error)
}

func (r *Repository) SaveProject(ctx context.Context, p *connection.ProjectRecord) error {
	// The update changes nothing; without one, RETURNING gives no row.
	return r.db.WithContext(ctx).Raw(`INSERT INTO connection.projects (id, app_name, app_host, original_name, name, created_at) VALUES (?, ?, ?, ?, ?, ?)
		ON CONFLICT (app_name, app_host, original_name) DO UPDATE SET original_name = excluded.original_name RETURNING id, name, created_at`,
		p.ID, p.App.Name, p.App.Host, p.OriginalName, p.Name, p.CreatedAt).Row().Scan(&p.ID, &p.Name, &p.CreatedAt)
}

func (r *Repository) FindProject(ctx context.Context, id uuid.UUID) (*connection.ProjectRecord, error) {
	var row connection.ProjectRecord
	return &row, common.StoreError(r.db.WithContext(ctx).Table("connection.projects").Where("id = ?", id).Take(&row).Error)
}

func (r *Repository) Projects(ctx context.Context) ([]connection.ProjectRecord, error) {
	var rows []connection.ProjectRecord
	err := r.db.WithContext(ctx).Table("connection.projects").Order("created_at DESC").Find(&rows).Error
	return rows, err
}

func (r *Repository) UpdateProject(ctx context.Context, p *connection.ProjectRecord, columns ...string) error {
	result := r.db.WithContext(ctx).Table("connection.projects").Where("id = ?", p.ID).Select(columns).Updates(p)
	if result.Error == nil && result.RowsAffected == 0 {
		return core.ErrNotFound
	}
	return result.Error
}

func (r *Repository) Folders(ctx context.Context) ([]connection.FolderRecord, error) {
	var rows []connection.FolderRecord
	err := r.db.WithContext(ctx).Raw(`SELECT * FROM (
		SELECT h.project_id, s.server_id, v.name AS server_name, s.working_directory AS path, h.id AS chat_id, h.label AS chat_label,
			s.last_activity_at AS last_used_at,
			row_number() OVER (PARTITION BY h.project_id, s.server_id, s.working_directory ORDER BY s.last_activity_at DESC) AS n
		FROM terminal.sessions AS s JOIN connection.chats AS h ON h.id = s.chat_id JOIN server.servers AS v ON v.id = s.server_id
	) AS folders WHERE n = 1 ORDER BY last_used_at DESC`).Scan(&rows).Error
	return rows, err
}

func (r *Repository) access(ctx context.Context) *gorm.DB {
	return r.db.WithContext(ctx).Table("(?) AS access_requests", r.db.Table("connection.access_requests AS a").
		Select("a.*, c.owner_id, c.label AS connection_label, h.label AS chat_label, v.purpose, s.name AS step_name").
		Joins("JOIN connection.connections AS c ON c.id = a.connection_id AND c.revoked_at IS NULL").
		Joins("LEFT JOIN connection.chats AS h ON h.id = a.chat_id").
		Joins("LEFT JOIN audit.activities AS v ON v.id = a.activity_id").Joins("LEFT JOIN audit.steps AS s ON s.id = a.step_id"))
}

func (r *Repository) CreateAccess(ctx context.Context, a *connection.AccessRecord) error {
	return r.db.WithContext(ctx).Table("connection.access_requests").Create(a).Error
}

func (r *Repository) FindAccess(ctx context.Context, id uuid.UUID) (*connection.AccessRecord, error) {
	var row connection.AccessRecord
	return &row, common.StoreError(r.access(ctx).Where("id = ?", id).Take(&row).Error)
}

func (r *Repository) PendingAccess(ctx context.Context, owner *uuid.UUID) ([]connection.AccessRecord, error) {
	query := r.access(ctx).Where("status = ?", connection.StatusPending)
	if owner != nil {
		query = query.Where("owner_id = ?", *owner)
	}
	var rows []connection.AccessRecord
	err := query.Order("created_at DESC").Find(&rows).Error
	return rows, err
}

func (r *Repository) DecideAccess(ctx context.Context, a *connection.AccessRecord) (bool, error) {
	result := r.db.WithContext(ctx).Table("connection.access_requests").Where("id = ? AND status = ?", a.ID, connection.StatusPending).
		Select("status", "decided_by_id", "decided_by_name", "decided_at", "arguments", "for_chat").Updates(a)
	return result.RowsAffected == 1, result.Error
}

func (r *Repository) MoveAccess(ctx context.Context, id uuid.UUID, from, to string) (bool, error) {
	values := map[string]any{"status": to}
	if to != connection.StatusApproved {
		values["arguments"] = nil // they can hold anything, and nobody needs them any more
	}
	result := r.db.WithContext(ctx).Table("connection.access_requests").Where("id = ? AND status = ?", id, from).Updates(values)
	return result.RowsAffected == 1, result.Error
}

func (r *Repository) ApprovedAccess(ctx context.Context, like *connection.AccessRecord, since time.Time) (*connection.AccessRecord, error) {
	var row connection.AccessRecord
	query := r.access(ctx).Where("connection_id = ? AND kind = ? AND status = ? AND task_id IS NULL AND decided_at >= ?", like.ConnectionID, like.Kind, connection.StatusApproved, since)
	for column, value := range map[string]any{"chat_id": like.ChatID, "object_id": like.ObjectID, "server_id": like.ServerID, "folder": like.Folder} {
		query = query.Where(column+" = ?", value)
	}
	return &row, common.StoreError(query.Order("decided_at").Take(&row).Error)
}

func (r *Repository) AllowedInChat(ctx context.Context, chatID, mcpID uuid.UUID, tool string) (bool, error) {
	var n int64
	err := r.db.WithContext(ctx).Table("connection.access_requests").
		Where("chat_id = ? AND for_chat AND object_id = ? AND tool = ?", chatID, mcpID, tool).Count(&n).Error
	return n > 0, err
}

func (r *Repository) AskAgain(ctx context.Context, mcpID uuid.UUID) error {
	return r.db.WithContext(ctx).Table("connection.access_requests").Where("for_chat AND object_id = ?", mcpID).Update("for_chat", false).Error
}

func (r *Repository) Granted(ctx context.Context, connectionID uuid.UUID, kind string) ([]uuid.UUID, error) {
	ids := []uuid.UUID{}
	err := r.db.WithContext(ctx).Table("connection.access_requests").
		Where("connection_id = ? AND kind = ? AND status = ?", connectionID, kind, connection.StatusApproved).Distinct().Pluck("object_id", &ids).Error
	return ids, err
}

// ChatAccounts returns, by AI account, the connections whose chat uses it as the user says.
func (r *Repository) ChatAccounts(ctx context.Context) (map[uuid.UUID][]core.Ref, error) {
	var rows []connection.Record
	if err := r.db.WithContext(ctx).Table("connection.connections").Select("id", "label", "chat_account_id").
		Where("revoked_at IS NULL AND chat_account_id IS NOT NULL").Order("label").Find(&rows).Error; err != nil {
		return nil, err
	}
	accounts := map[uuid.UUID][]core.Ref{}
	for _, c := range rows {
		accounts[*c.ChatAccountID] = append(accounts[*c.ChatAccountID], core.Ref{ID: c.ID, Name: c.Label})
	}
	return accounts, nil
}
