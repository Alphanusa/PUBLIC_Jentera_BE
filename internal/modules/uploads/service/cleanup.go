package service

import (
	"context"
	"time"

	"template/internal/common"
	repository "template/internal/modules/uploads/repository"

	"github.com/gofiber/fiber/v3/log"
)

// cleanupBatchSize membatasi jumlah upload yang dibersihkan per putaran.
// shortcut: maksimal 1000 upload terbengkalai dan 1000 upload milik user yang dihapus
// per putaran; naikkan atau ulangi per batch bila dalam satu interval ada lebih banyak.
const cleanupBatchSize = 1000

// StartCleanup menjalankan CleanupStale dan CleanupDeletedUsers setiap interval
// sampai ctx dibatalkan. Aman dijalankan di beberapa replica sekaligus: abort/hapus
// objek yang sudah hilang tidak dianggap error, dan menandai failed serta soft
// delete bersifat idempoten.
func (s *Service) StartCleanup(ctx context.Context, interval, maxAge time.Duration) {
	common.Background.Go("uploads cleanup failed", func() {
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if n, err := s.CleanupStale(ctx, maxAge); err != nil {
					log.Errorf("uploads cleanup failed: %v", err)
				} else if n > 0 {
					log.Infof("uploads cleanup: removed %d abandoned uploads", n)
				}
				if n, err := s.CleanupDeletedUsers(ctx); err != nil {
					log.Errorf("uploads cleanup of deleted users failed: %v", err)
				} else if n > 0 {
					log.Infof("uploads cleanup: removed %d uploads of deleted users", n)
				}
			}
		}
	})
}

// CleanupDeletedUsers removes the uploads of deleted users, at most
// cleanupBatchSize per call, the way Abort removes one for its owner: a pending
// multipart upload is aborted, any other object deleted, and the record
// soft-deleted. A pending upload stays pending, so CleanupStale later removes an
// object still stored through its PUT URL. An upload whose object cannot be
// removed keeps its record and is tried again on the next call.
func (s *Service) CleanupDeletedUsers(ctx context.Context) (int, error) {
	if s.s3 == nil {
		return 0, ErrStorageDisabled
	}
	files, err := s.repo.FindOwnedByDeletedUsers(ctx, cleanupBatchSize)
	if err != nil {
		return 0, err
	}
	removed := 0
	for i := range files {
		file := &files[i]
		if err := s.removeObject(ctx, file, file.S3UploadID != "" && file.Status == repository.StatusPending); err != nil {
			log.Errorf("uploads cleanup: removing object %s of a deleted user failed: %v", file.ObjectKey, err)
			continue
		}
		if err := s.repo.Delete(ctx, file); err != nil {
			return removed, err
		}
		removed++
	}
	return removed, nil
}

// CleanupStale membatalkan upload yang masih pending lebih lama dari maxAge. Record
// lebih dulu diklaim (pending -> failed, bersyarat), sehingga upload yang baru saja
// di-complete oleh request lain tidak ikut terhapus. Lalu multipart di-abort (atau
// objek single-PUT dihapus) dan record di-soft delete. Upload pending yang sudah
// dihapus ikut diproses: objek yang di-PUT lewat URL yang masih berlaku setelah
// DELETE juga terhapus. Bila objeknya gagal dihapus, upload dikembalikan ke pending
// sehingga putaran berikutnya mencoba lagi.
func (s *Service) CleanupStale(ctx context.Context, maxAge time.Duration) (int, error) {
	if s.s3 == nil {
		return 0, ErrStorageDisabled
	}
	files, err := s.repo.FindStalePending(ctx, time.Now().Add(-maxAge), cleanupBatchSize)
	if err != nil {
		return 0, err
	}
	cleaned := 0
	for i := range files {
		file := &files[i]
		claimed, err := s.repo.ClaimStale(ctx, file.ID)
		if err != nil {
			return cleaned, err
		}
		if !claimed {
			continue
		}
		if err := s.removeObject(ctx, file, file.S3UploadID != ""); err != nil {
			log.Errorf("uploads cleanup: removing object %s failed: %v", file.ObjectKey, err)
			// The job never looks at a failed upload again, so the object would be
			// left behind for good: put the upload back for the next round.
			if err := s.repo.ReleaseStale(ctx, file.ID); err != nil {
				return cleaned, err
			}
			continue
		}
		if err := s.repo.Delete(ctx, file); err != nil {
			return cleaned, err
		}
		cleaned++
	}
	return cleaned, nil
}
