package service

import (
	"context"
	"template/internal/common"
	repository "template/internal/modules/template/repository"

	"github.com/gofiber/fiber/v3/log"
	"github.com/google/uuid"
	"gorm.io/gorm"
)

// ChangesChannel is an example realtime channel. After every successful write it
// receives {"action": "created" | "updated" | "deleted", "id": "<uuid>"}.
const ChangesChannel = "template:changes"

// Repository adalah query template yang dipakai service ini.
// *repository.Repository memenuhinya; tes memakai fake.
type Repository interface {
	Create(ctx context.Context, template *repository.Template) error
	FindByID(ctx context.Context, id uuid.UUID) (*repository.Template, error)
	Update(ctx context.Context, template *repository.Template) error
	Delete(ctx context.Context, template *repository.Template) error
	BaseQuery() *gorm.DB
}

// Publisher mengirim event realtime ke sebuah channel. *common.Centrifugo memenuhinya.
type Publisher interface {
	Publish(ctx context.Context, channel string, data any) error
}

// Service mengelola template dan memberi tahu subscriber setiap ada perubahan.
type Service struct {
	repo      Repository
	publisher Publisher
}

// New membuat Service template.
func New(repo Repository, publisher Publisher) *Service {
	return &Service{repo: repo, publisher: publisher}
}

// publishChange tells subscribers that a template changed. A failed publish is only
// logged: the write itself succeeded and must not be reported as failed. The write
// is already saved, so the event goes out even if the request's deadline has passed.
func (s *Service) publishChange(ctx context.Context, action string, id uuid.UUID) {
	ctx, cancel := common.Detach(ctx)
	defer cancel()
	err := s.publisher.Publish(ctx, ChangesChannel, map[string]string{"action": action, "id": id.String()})
	if err != nil {
		log.Warnw("Realtime publish failed", "channel", ChangesChannel, "error", err)
	}
}

// Create membuat template baru.
func (s *Service) Create(ctx context.Context, value string) (*repository.Template, error) {
	template := &repository.Template{Value: value}
	if err := s.repo.Create(ctx, template); err != nil {
		return nil, err
	}
	s.publishChange(ctx, "created", template.ID)
	return template, nil
}

// Get mengembalikan template berdasarkan id.
func (s *Service) Get(ctx context.Context, id uuid.UUID) (*repository.Template, error) {
	return s.repo.FindByID(ctx, id)
}

// Update memperbarui value template berdasarkan id.
func (s *Service) Update(ctx context.Context, id uuid.UUID, value string) (*repository.Template, error) {
	template, err := s.repo.FindByID(ctx, id)
	if err != nil {
		return nil, err
	}
	template.Value = value
	if err := s.repo.Update(ctx, template); err != nil {
		return nil, err
	}
	s.publishChange(ctx, "updated", template.ID)
	return template, nil
}

// Delete menghapus template berdasarkan id.
func (s *Service) Delete(ctx context.Context, id uuid.UUID) error {
	template, err := s.repo.FindByID(ctx, id)
	if err != nil {
		return err
	}
	if err := s.repo.Delete(ctx, template); err != nil {
		return err
	}
	s.publishChange(ctx, "deleted", template.ID)
	return nil
}

// ListQuery mengembalikan query dasar untuk paginate template.
func (s *Service) ListQuery() *gorm.DB {
	return s.repo.BaseQuery()
}
