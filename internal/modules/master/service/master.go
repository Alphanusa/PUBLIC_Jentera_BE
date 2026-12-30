package service

import (
	"context"
	repository "template/internal/modules/master/repository"

	"github.com/google/uuid"
)

// Repository adalah query master yang dipakai service ini.
// *repository.Repository memenuhinya.
type Repository interface {
	Create(ctx context.Context, master *repository.Master) error
	FindByCategory(ctx context.Context, category repository.MasterCategory) ([]repository.Master, error)
	FindByIDAndCategory(ctx context.Context, id uuid.UUID, category repository.MasterCategory) (*repository.Master, error)
	UpdateValue(ctx context.Context, master *repository.Master, value string) error
	Delete(ctx context.Context, master *repository.Master) error
}

// Service mengelola data master.
type Service struct {
	repo Repository
}

// New membuat Service master.
func New(repo Repository) *Service {
	return &Service{repo: repo}
}

// Create membuat master baru pada kategori tertentu.
func (s *Service) Create(ctx context.Context, category repository.MasterCategory, value string) (*repository.Master, error) {
	master := &repository.Master{
		Value:    value,
		Category: category,
	}
	if err := s.repo.Create(ctx, master); err != nil {
		return nil, err
	}
	return master, nil
}

// List mengembalikan seluruh master pada satu kategori.
func (s *Service) List(ctx context.Context, category repository.MasterCategory) ([]repository.Master, error) {
	return s.repo.FindByCategory(ctx, category)
}

// Get mengembalikan satu master berdasarkan id dan kategori.
func (s *Service) Get(ctx context.Context, id uuid.UUID, category repository.MasterCategory) (*repository.Master, error) {
	return s.repo.FindByIDAndCategory(ctx, id, category)
}

// Update memperbarui value sebuah master berdasarkan id dan kategori.
func (s *Service) Update(ctx context.Context, id uuid.UUID, category repository.MasterCategory, value string) (*repository.Master, error) {
	master, err := s.repo.FindByIDAndCategory(ctx, id, category)
	if err != nil {
		return nil, err
	}
	if err := s.repo.UpdateValue(ctx, master, value); err != nil {
		return nil, err
	}
	return master, nil
}

// Delete menghapus master berdasarkan id dan kategori.
func (s *Service) Delete(ctx context.Context, id uuid.UUID, category repository.MasterCategory) error {
	master, err := s.repo.FindByIDAndCategory(ctx, id, category)
	if err != nil {
		return err
	}
	return s.repo.Delete(ctx, master)
}
