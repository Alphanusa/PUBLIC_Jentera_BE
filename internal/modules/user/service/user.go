package service

import (
	"context"
	"strings"
	"time"

	"template/internal/common"
	"template/internal/common/permission"
	repository "template/internal/modules/user/repository"

	"github.com/google/uuid"
	"golang.org/x/crypto/bcrypt"
	"gorm.io/gorm"
)

// Repository adalah query user yang dipakai service ini.
// *repository.Repository memenuhinya.
type Repository interface {
	// Create menyimpan user beserta keanggotaannya di groupIDs dalam satu transaksi.
	Create(ctx context.Context, user *repository.User, groupIDs []uuid.UUID) error
	FindByID(ctx context.Context, id uuid.UUID) (*repository.User, error)
	// Update hanya menulis kolom columns milik user, dan mengembalikan
	// gorm.ErrRecordNotFound bila user sudah dihapus sementara itu.
	Update(ctx context.Context, user *repository.User, columns ...string) error
	// UpdateNewEmail adalah Update untuk email baru: link email yang sudah dikirim
	// kepada user ikut tidak berlaku.
	UpdateNewEmail(ctx context.Context, user *repository.User, columns ...string) error
	Delete(ctx context.Context, user *repository.User) error
	BaseQuery() *gorm.DB
}

// SessionRevoker mencabut seluruh session milik user. Repository modul auth memenuhinya.
type SessionRevoker interface {
	DeleteSessionsByUser(ctx context.Context, userID uuid.UUID) error
}

// Groups mengatur keanggotaan grup permission dan versi permission.
// *authservice.Permissions memenuhinya.
type Groups interface {
	// CheckGroups mengembalikan *common.ValidationError bila ada ID yang bukan grup.
	CheckGroups(ctx context.Context, ids []uuid.UUID) error
	// NewUserGroups mengembalikan grup yang dimasuki user baru: groupIDs, atau grup
	// default bila kosong.
	NewUserGroups(ctx context.Context, groupIDs []uuid.UUID) ([]uuid.UUID, error)
	// LeaveAll mengeluarkan user dari semua grup dan menaikkan versi permission.
	LeaveAll(ctx context.Context, userID uuid.UUID) error
	// InvalidateTokens menaikkan versi permission, sehingga access token lama ditolak.
	InvalidateTokens(ctx context.Context) error
	// CanAssign menolak (*common.ForbiddenError) grup yang memberi node di luar actor.
	CanAssign(ctx context.Context, actor permission.Set, groupIDs []uuid.UUID) error
	// CanManage menolak (*common.ForbiddenError) user yang punya node di luar actor.
	CanManage(ctx context.Context, actor permission.Set, userID uuid.UUID) error
}

// Verifier mengirim link verifikasi ke email user di latar belakang; kegagalan
// hanya dicatat di log, karena user bisa meminta link baru lewat
// POST /v1/auth/verify-email/resend. *authservice.Service memenuhinya.
type Verifier interface {
	// SendsEmail false berarti API berjalan tanpa email (MAIL_PROVIDER=none): email
	// dianggap terverifikasi dan tidak ada link yang dikirim.
	SendsEmail() bool
	SendVerification(ctx context.Context, user *repository.User)
}

// Recorder writes the security audit log; a failed write is only logged, never
// returned. *auditservice.Service satisfies it.
type Recorder interface {
	Record(ctx context.Context, action string, actor, target uuid.UUID, details map[string]any)
}

// Service mengelola user oleh admin. Every change is recorded in the audit log,
// with the caller of the request (common.UserID) as the actor and the user as the
// target.
type Service struct {
	users    Repository
	sessions SessionRevoker
	groups   Groups
	verifier Verifier
	audit    Recorder
}

// New membuat Service user.
func New(users Repository, sessions SessionRevoker, groups Groups, verifier Verifier, audit Recorder) *Service {
	return &Service{users: users, sessions: sessions, groups: groups, verifier: verifier, audit: audit}
}

// Create membuat user baru dengan password yang sudah di-hash di groupIDs (atau di
// grup default bila kosong). Grup dicek lebih dulu, lalu user dan keanggotaannya
// disimpan dalam satu transaksi, sehingga tidak ada user tanpa grup: bila
// penyimpanan gagal, tidak ada yang tersimpan, dan request yang diulang tidak
// mendapat 409. User baru menerima link verifikasi, yang sekaligus menjadi
// undangannya; sebelum membukanya, user belum bisa login. Tanpa email, user baru
// langsung terverifikasi.
func (s *Service) Create(ctx context.Context, actor permission.Set, name, email, password string, groupIDs []uuid.UUID) (*repository.User, error) {
	if err := s.groups.CheckGroups(ctx, groupIDs); err != nil {
		return nil, err
	}
	if err := s.groups.CanAssign(ctx, actor, groupIDs); err != nil {
		return nil, err
	}
	groups, err := s.groups.NewUserGroups(ctx, groupIDs)
	if err != nil {
		return nil, err
	}
	hashed, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		return nil, err
	}

	user := &repository.User{
		Name:     name,
		Email:    email,
		Password: string(hashed),
	}
	sendsEmail := s.verifier.SendsEmail()
	if !sendsEmail {
		now := time.Now()
		user.EmailVerifiedAt = &now
	}
	if err := s.users.Create(ctx, user, groups); err != nil {
		return nil, err
	}
	s.audit.Record(ctx, "user.created", common.UserID(ctx), user.ID, map[string]any{"email": user.Email, "group_ids": groups})
	if sendsEmail {
		s.verifier.SendVerification(ctx, user)
	}
	return user, nil
}

// GetByID mengembalikan user berdasarkan id.
func (s *Service) GetByID(ctx context.Context, id uuid.UUID) (*repository.User, error) {
	return s.users.FindByID(ctx, id)
}

// Update memperbarui user. Password hanya diganti bila tidak kosong. Mengganti
// password atau email hanya boleh bila actor memiliki semua permission user itu,
// supaya tidak bisa mengambil alih akun yang haknya lebih besar. Grup dan
// permission user diatur lewat API modul auth. Email baru harus diverifikasi lagi:
// link dikirim ke alamat baru, dan user belum bisa login sebelum membukanya. Tanpa
// email, verifikasi tidak di-reset dan tidak ada yang dikirim. The audit log gets
// user.updated when the name or the email changed (with the old and new email),
// and user.password_set when the password was replaced.
//
// user is the stored user as GetByID returned it: the controller has already read
// it to tell whether the change needs sudo, so Update does not read it again.
func (s *Service) Update(ctx context.Context, actor permission.Set, user *repository.User, name, email, password string) (*repository.User, error) {
	id := user.ID
	oldName, oldEmail := user.Name, user.Email
	emailChanged := !strings.EqualFold(email, user.Email)
	reverify := emailChanged && s.verifier.SendsEmail()
	if password != "" || emailChanged {
		if err := s.groups.CanManage(ctx, actor, id); err != nil {
			return nil, err
		}
	}

	// Hanya kolom yang diubah request ini yang ditulis, supaya perubahan sejak user
	// dibaca, mis. password baru yang diset user sendiri, tidak tertimpa.
	user.Name = name
	columns := []string{"name"}
	save := s.users.Update
	if emailChanged {
		user.Email = email
		columns = append(columns, "email")
		save = s.users.UpdateNewEmail
	}
	if reverify {
		user.EmailVerifiedAt = nil
		columns = append(columns, "email_verified_at")
	}

	if password != "" {
		hashed, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
		if err != nil {
			return nil, err
		}
		user.Password = string(hashed)
		columns = append(columns, "password")
	}

	if err := save(ctx, user, columns...); err != nil {
		return nil, err
	}
	details := map[string]any{}
	var changed []string
	if name != oldName {
		changed = append(changed, "name")
	}
	if emailChanged {
		changed = append(changed, "email")
		details["old_email"], details["new_email"] = oldEmail, user.Email // normalized by the save
	}
	if len(changed) > 0 {
		details["changed"] = changed
		s.audit.Record(ctx, "user.updated", common.UserID(ctx), id, details)
	}
	if password != "" {
		s.audit.Record(ctx, "user.password_set", common.UserID(ctx), id, nil)
	}
	// Password diganti admin: session lama user ini tidak boleh tetap hidup, dan
	// access token-nya ditolak begitu versi permission naik. Password baru sudah
	// tersimpan, jadi langkah ini tetap dijalankan walau batas waktu request lewat.
	if password != "" {
		ctx, cancel := common.Detach(ctx)
		defer cancel()
		if err := s.sessions.DeleteSessionsByUser(ctx, id); err != nil {
			return nil, err
		}
		if err := s.groups.InvalidateTokens(ctx); err != nil {
			return nil, err
		}
	}
	if reverify {
		s.verifier.SendVerification(ctx, user)
	}
	return user, nil
}

// Delete menghapus user berdasarkan id beserta grup, permission, dan seluruh
// session-nya. Soft delete tidak memicu ON DELETE CASCADE, jadi semuanya dihapus
// di sini. Versi permission naik, sehingga access token user ini ikut ditolak.
// actor wajib memiliki semua permission user itu. Dari dua request yang menghapus
// user yang sama, hanya yang benar-benar menghapusnya yang dicatat (user.deleted);
// yang lain mendapat gorm.ErrRecordNotFound.
func (s *Service) Delete(ctx context.Context, actor permission.Set, id uuid.UUID) error {
	user, err := s.users.FindByID(ctx, id)
	if err != nil {
		return err
	}
	if err := s.groups.CanManage(ctx, actor, id); err != nil {
		return err
	}
	if err := s.groups.LeaveAll(ctx, id); err != nil {
		return err
	}
	// The user has lost its groups: finish the delete even if the request's
	// deadline passes.
	ctx, cancel := common.Detach(ctx)
	defer cancel()
	if err := s.users.Delete(ctx, user); err != nil {
		return err
	}
	s.audit.Record(ctx, "user.deleted", common.UserID(ctx), id, map[string]any{"email": user.Email})
	return s.sessions.DeleteSessionsByUser(ctx, id)
}

// ListQuery mengembalikan query dasar untuk paginate user.
func (s *Service) ListQuery() *gorm.DB {
	return s.users.BaseQuery()
}
