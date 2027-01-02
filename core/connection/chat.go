package connection

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/google/uuid"

	"github.com/alphanusa/public_jentera_be/core"
	"github.com/alphanusa/public_jentera_be/core/audit"
	"github.com/alphanusa/public_jentera_be/core/permission"
)

// Chat is a chat as the API shows it.
type Chat struct {
	ID             uuid.UUID `json:"id"`
	Label          string    `json:"label"`
	Connection     core.Ref  `json:"connection"`
	App            App       `json:"app"`
	Project        *core.Ref `json:"project"`
	ActiveSessions int       `json:"active_sessions"`
	LastActiveAt   time.Time `json:"last_active_at"`
	CreatedAt      time.Time `json:"created_at"`
}

func viewChat(row *ChatRecord) *Chat {
	return &Chat{ID: row.ID, Label: row.Label, Connection: core.Ref{ID: row.ConnectionID, Name: row.ConnectionLabel}, App: row.App,
		Project: core.RefOf(row.ProjectID, row.ProjectName), ActiveSessions: row.ActiveSessions, LastActiveAt: row.LastActiveAt, CreatedAt: row.CreatedAt}
}

// Folder is a folder that a project works in.
type Folder struct {
	Server     core.Ref  `json:"server"`
	Path       string    `json:"path"`
	Branch     *string   `json:"branch"`
	Chat       core.Ref  `json:"chat"`
	LastUsedAt time.Time `json:"last_used_at"`
}

// Project is a project with its chats. The one without an id holds the chats that are
// in no project.
type Project struct {
	ID             *uuid.UUID  `json:"id"`
	Name           string      `json:"name"`
	OriginalName   string      `json:"original_name"`
	App            *App        `json:"app"`
	References     []Reference `json:"references"`
	Chats          []*Chat     `json:"chats"`
	Servers        []core.Ref  `json:"servers"`
	Folders        []Folder    `json:"folders"`
	ActiveSessions int         `json:"active_sessions"`
	LastActiveAt   *time.Time  `json:"last_active_at"`
}

func (s *Service) projectChanged(id *uuid.UUID) {
	s.events.Publish(core.Event{Type: "project.updated", Data: map[string]*uuid.UUID{"id": id}, Permission: permission.SessionRead})
}

// Registration is what a chat says about itself.
type Registration struct {
	ID      *uuid.UUID // of an earlier registration
	Label   string
	Project string  // with ID only for a chat that never had one
	Summary *string // nil leaves the stored one
}

// Register creates or finds the chat in the connection. What a user corrected stays.
func (s *Service) Register(ctx context.Context, g *Grant, in Registration) (*ChatRecord, error) {
	in.Label, in.Project = strings.TrimSpace(in.Label), strings.TrimSpace(in.Project)
	now := time.Now()
	var chat *ChatRecord
	if in.ID != nil {
		found, err := s.Chat(ctx, g, *in.ID)
		if err != nil {
			return nil, err
		}
		columns, joins := []string{"last_active_at"}, in.Project != "" && found.ProjectID == nil && found.OriginalProject == ""
		if joins {
			if found.ProjectID, err = s.saveProject(ctx, g, in.Project); err != nil {
				return nil, err
			}
			found.OriginalProject, columns = in.Project, append(columns, "project_id", "original_project")
		}
		found.LastActiveAt = now
		if err := s.repo.UpdateChat(ctx, found, columns...); errors.Is(err, core.ErrDuplicate) {
			return nil, core.Conflict("chat_exists", "That project already has a chat with this label. Register with the label and project_name, without controller_id, to continue that one")
		} else if err != nil {
			return nil, err
		}
		if joins {
			s.projectChanged(nil)
			s.renames(ctx)
		}
		chat = found
	} else {
		if in.Label == "" {
			return nil, core.NewError(http.StatusBadRequest, "label_required", "Isi label chat, misalnya judulnya")
		}
		var project *uuid.UUID
		if in.Project != "" {
			var err error
			if project, err = s.saveProject(ctx, g, in.Project); err != nil {
				return nil, err
			}
		}
		chat = &ChatRecord{ID: core.NewID(), ConnectionID: g.Connection.ID, ProjectID: project, OriginalLabel: in.Label, OriginalProject: in.Project,
			Label: in.Label, CreatedAt: now, LastActiveAt: now}
		id := chat.ID
		if err := s.repo.SaveChat(ctx, chat); err != nil {
			return nil, err
		}
		if chat.ID == id {
			ref := core.Ref{ID: chat.ID, Name: chat.Label}
			s.audit.Record(core.WithVia(ctx, core.Via{Connection: g.Ref(), Chat: &ref}), audit.Entry{Action: "chat.register", Details: map[string]any{"project": in.Project}})
		}
	}
	if in.Summary != nil && *in.Summary != chat.Summary {
		chat.Summary = *in.Summary
		if err := s.repo.UpdateChat(ctx, chat, "summary"); err != nil {
			return nil, err
		}
	}
	s.projectChanged(chat.ProjectID)
	return s.repo.FindChat(ctx, chat.ID)
}

// GaveRole notes which version of the guide of its role a chat has now.
func (s *Service) GaveRole(ctx context.Context, chatID uuid.UUID, version string) error {
	return s.repo.UpdateChat(ctx, &ChatRecord{ID: chatID, RoleVersion: version}, "role_version")
}

func (s *Service) saveProject(ctx context.Context, g *Grant, name string) (*uuid.UUID, error) {
	p := &ProjectRecord{ID: core.NewID(), App: g.Connection.App, OriginalName: name, Name: name, CreatedAt: time.Now()}
	return &p.ID, s.repo.SaveProject(ctx, p)
}

// noProject holds the work of chats without a project. No folderName starts with "_".
const noProject = "_tanpa-project"

// WorkFolder is where the chat works, below the project folder of each server. Chats of
// one project share it, and corrected names do not move it.
func (r *ChatRecord) WorkFolder() string {
	if r.ProjectOriginal != nil {
		return folderName(*r.ProjectOriginal)
	}
	return noProject + "/" + r.CreatedAt.Local().Format(time.DateOnly) + "-" + folderName(r.OriginalLabel)
}

// folderName makes a name of a chat or project fit for a folder on every system, and for a
// command without quotes: small letters, digits, and dashes.
func folderName(name string) string {
	words := strings.FieldsFunc(strings.ToLower(name), func(r rune) bool { return !unicode.In(r, unicode.L, unicode.M, unicode.Nd) })
	runes := []rune(strings.Join(words, "-"))
	return cmp.Or(strings.Trim(string(runes[:min(len(runes), 60)]), "-"), "tanpa-nama")
}

// Ref names the connection.
func (g *Grant) Ref() core.Ref { return core.Ref{ID: g.Connection.ID, Name: g.Connection.Label} }

// Chat returns a chat of the connection.
func (s *Service) Chat(ctx context.Context, g *Grant, id uuid.UUID) (*ChatRecord, error) {
	chat, err := s.repo.FindChat(ctx, id)
	if err != nil {
		return nil, err
	}
	if chat.ConnectionID != g.Connection.ID {
		return nil, core.ErrNotFound
	}
	return chat, nil
}

// Chats returns the chats of one connection, the last active first.
func (s *Service) Chats(ctx context.Context, g *Grant) ([]ChatRecord, error) {
	return s.repo.Chats(ctx, ChatFilter{ConnectionID: g.Connection.ID})
}

// ChatChange holds the fields to change; nil leaves one as it is.
type ChatChange struct {
	Label *string
	// ProjectID points to a nil id for no project.
	ProjectID **uuid.UUID
}

// UpdateChat corrects what a chat said about itself.
func (s *Service) UpdateChat(ctx context.Context, id uuid.UUID, change ChatChange) (*Chat, error) {
	chat, err := s.repo.FindChat(ctx, id)
	if err != nil {
		return nil, err
	}
	var columns []string
	before := chat.ProjectID
	if change.Label != nil && *change.Label != chat.Label {
		chat.Label, columns = *change.Label, append(columns, "label")
	}
	if change.ProjectID != nil {
		if *change.ProjectID != nil {
			project, err := s.repo.FindProject(ctx, **change.ProjectID)
			if err != nil {
				return nil, err
			}
			if project.App != chat.App {
				return nil, core.NewError(http.StatusBadRequest, "other_app", "Project itu milik aplikasi lain")
			}
		}
		chat.ProjectID, columns = *change.ProjectID, append(columns, "project_id")
	}
	if len(columns) > 0 {
		if err := s.repo.UpdateChat(ctx, chat, columns...); err != nil {
			return nil, err
		}
		if chat, err = s.repo.FindChat(ctx, id); err != nil {
			return nil, err
		}
		s.projectChanged(before)
		s.projectChanged(chat.ProjectID)
		s.renames(ctx)
	}
	return viewChat(chat), nil
}

// Projects returns every project, the last active first, and at the end the chats that
// are in none.
func (s *Service) Projects(ctx context.Context) ([]*Project, error) {
	rows, err := s.repo.Projects(ctx)
	if err != nil {
		return nil, err
	}
	chats, err := s.repo.Chats(ctx, ChatFilter{})
	if err != nil {
		return nil, err
	}
	folders, err := s.repo.Folders(ctx)
	if err != nil {
		return nil, err
	}
	none := &Project{References: []Reference{}, Chats: []*Chat{}, Servers: []core.Ref{}, Folders: []Folder{}}
	byID := map[uuid.UUID]*Project{}
	list := make([]*Project, 0, len(rows)+1)
	for _, row := range rows {
		p := &Project{ID: &row.ID, Name: row.Name, OriginalName: row.OriginalName, App: &row.App, References: row.References, Chats: []*Chat{}, Servers: []core.Ref{}, Folders: []Folder{}}
		byID[row.ID] = p
		list = append(list, p)
	}
	of := func(id *uuid.UUID) *Project {
		if id != nil && byID[*id] != nil {
			return byID[*id]
		}
		return none
	}
	for i := range chats {
		p, chat := of(chats[i].ProjectID), viewChat(&chats[i])
		p.Chats = append(p.Chats, chat)
		p.ActiveSessions += chat.ActiveSessions
		if p.LastActiveAt == nil || chat.LastActiveAt.After(*p.LastActiveAt) {
			p.LastActiveAt = &chat.LastActiveAt
		}
	}
	for _, f := range folders {
		p, server := of(f.ProjectID), core.Ref{ID: f.ServerID, Name: f.ServerName}
		if !slices.Contains(p.Servers, server) {
			p.Servers = append(p.Servers, server)
		}
		if f.Path != "" {
			p.Folders = append(p.Folders, Folder{Server: server, Path: f.Path, Chat: core.Ref{ID: f.ChatID, Name: f.ChatLabel}, LastUsedAt: f.LastUsedAt})
		}
	}
	slices.SortStableFunc(list, func(a, b *Project) int {
		switch {
		case a.LastActiveAt == nil && b.LastActiveAt == nil:
			return 0
		case a.LastActiveAt == nil:
			return 1
		case b.LastActiveAt == nil:
			return -1
		}
		return b.LastActiveAt.Compare(*a.LastActiveAt)
	})
	if len(none.Chats) > 0 {
		list = append(list, none)
	}
	return list, nil
}

func (s *Service) Project(ctx context.Context, id uuid.UUID) (*Project, error) {
	list, err := s.Projects(ctx)
	if err != nil {
		return nil, err
	}
	for _, p := range list {
		if p.ID != nil && *p.ID == id {
			return p, nil
		}
	}
	return nil, core.ErrNotFound
}

// ProjectChange holds the fields to change; nil leaves one as it is.
type ProjectChange struct {
	Name       *string // later registrations do not change it back
	References *[]Reference
}

// UpdateProject changes what a user says about a project.
func (s *Service) UpdateProject(ctx context.Context, id uuid.UUID, change ProjectChange) (*Project, error) {
	row, columns := &ProjectRecord{ID: id}, []string{}
	if change.Name != nil {
		row.Name, columns = *change.Name, append(columns, "name")
	}
	if change.References != nil {
		var err error
		if row.References, err = cleanReferences(*change.References); err != nil {
			return nil, err
		}
		columns = append(columns, "refs")
	}
	if len(columns) == 0 {
		return s.Project(ctx, id)
	}
	if err := s.repo.UpdateProject(ctx, row, columns...); err != nil {
		return nil, err
	}
	s.projectChanged(&id)
	if change.Name != nil {
		s.renames(ctx)
	}
	project, err := s.Project(ctx, id)
	if err == nil && change.References != nil { // agents act on them, so it stays known who wrote them
		s.audit.Record(ctx, audit.Entry{Action: "project.references", Details: map[string]any{"project": project.Name, "references": project.References}})
	}
	return project, err
}
