package service

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"time"

	"template/internal/common"
	authmw "template/internal/modules/auth/middleware"
	authrepo "template/internal/modules/auth/repository"
	userrepo "template/internal/modules/user/repository"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"golang.org/x/crypto/bcrypt"
	"gorm.io/gorm"
)

var (
	// ErrInvalidCredentials dikembalikan saat password tidak cocok.
	ErrInvalidCredentials = errors.New("invalid credentials")
	// ErrInvalidRefreshToken dikembalikan saat refresh token tidak valid atau kadaluarsa.
	ErrInvalidRefreshToken = errors.New("invalid or expired refresh token")
	// ErrSessionEnded dikembalikan saat session milik access token sudah logout atau kadaluarsa.
	ErrSessionEnded = errors.New("session ended")
)

// UserRepository adalah query user yang dipakai service auth.
// *userrepo.Repository memenuhinya.
type UserRepository interface {
	// Create stores the user and its memberships of groupIDs in one transaction.
	Create(ctx context.Context, user *userrepo.User, groupIDs []uuid.UUID) error
	FindByEmail(ctx context.Context, email string) (*userrepo.User, error)
	FindByID(ctx context.Context, id uuid.UUID) (*userrepo.User, error)
	Update(ctx context.Context, user *userrepo.User, columns ...string) error
	UpdateNewEmail(ctx context.Context, user *userrepo.User, columns ...string) error
}

// SessionRepository adalah query session yang dipakai service auth.
// *authrepo.Repository memenuhinya.
type SessionRepository interface {
	CreateSession(ctx context.Context, session *authrepo.Session) error
	FindActiveSessionByTokenHash(ctx context.Context, tokenHash string) (*authrepo.Session, error)
	RotateSession(ctx context.Context, id uuid.UUID, oldTokenHash, newTokenHash string, expiresAt time.Time) (bool, error)
	FindActiveSessionsByUser(ctx context.Context, userID uuid.UUID) ([]authrepo.Session, error)
	DeleteSessionByTokenHash(ctx context.Context, tokenHash string) (*authrepo.Session, error)
	DeleteUserSession(ctx context.Context, id, userID uuid.UUID) error
	DeleteSessionsByUser(ctx context.Context, userID uuid.UUID) error
	DeleteExpiredSessions(ctx context.Context) (int64, error)
	StartSudo(ctx context.Context, id, userID uuid.UUID, until time.Time) (bool, error)
}

// Recorder writes the security audit log. Record never fails the action: a failed
// write is only logged. actor and target are uuid.Nil when there is none, and
// details never hold a password, token, link, or token hash.
// *auditservice.Service satisfies it.
type Recorder interface {
	Record(ctx context.Context, action string, actor, target uuid.UUID, details map[string]any)
}

// Config berisi pengaturan token dari env.
type Config struct {
	SecretKey string
	// AccessTokenTTL adalah umur JWT access token.
	AccessTokenTTL time.Duration
	// RefreshTokenTTL adalah perpanjangan session setiap kali refresh.
	RefreshTokenTTL time.Duration
	// RefreshTokenMaxLifetime adalah batas absolut session sejak login.
	RefreshTokenMaxLifetime time.Duration
	// SudoTTL adalah lama konfirmasi password (sudo) berlaku untuk aksi sensitif.
	SudoTTL time.Duration
	// FrontendURL adalah awal link di email (FRONTEND_URL).
	FrontendURL string
	// VerifyTokenTTL adalah lama link verifikasi email berlaku.
	VerifyTokenTTL time.Duration
	// ResetTokenTTL adalah lama link reset password berlaku.
	ResetTokenTTL time.Duration
	// NoMail berarti API berjalan tanpa email (MAIL_PROVIDER=none): email dianggap
	// terverifikasi, login dan refresh tidak memeriksa verifikasi, dan change-email
	// langsung mengganti email.
	NoMail bool
}

// Service menangani login, refresh token, session, dan password.
type Service struct {
	users    UserRepository
	sessions SessionRepository
	tokens   TokenRepository
	perms    *Permissions
	mailer   common.Mailer
	audit    Recorder
	cfg      Config
	// logins mengunci login per email, sudos mengunci sudo dan change-password per
	// user, setelah terlalu banyak password salah.
	logins *lockout
	sudos  *lockout
}

// New membuat Service auth. cache menyimpan hitungan password salah dan kuncinya;
// mailer mengirim link verifikasi email dan reset password; audit records logins,
// sudo, sessions, and account changes.
func New(users UserRepository, sessions SessionRepository, tokens TokenRepository, perms *Permissions, cache common.CacheProvider, mailer common.Mailer, audit Recorder, cfg Config) *Service {
	return &Service{
		users: users, sessions: sessions, tokens: tokens, perms: perms, mailer: mailer, audit: audit, cfg: cfg,
		logins: newLockout(cache, "login"),
		sudos:  newLockout(cache, "sudo"),
	}
}

// generateAccessToken menerbitkan JWT access token berisi permission user saat ini,
// untuk session tersebut, beserta masa sudo session itu bila masih berlaku.
// Umurnya AccessTokenTTL, tetapi token berakhir paling lambat saat grup atau node
// user yang paling cepat kadaluarsa berakhir, supaya refresh sesudahnya membawa
// permission tanpa grant itu.
func (s *Service) generateAccessToken(ctx context.Context, user *userrepo.User, session *authrepo.Session) (string, error) {
	perms, version, until, err := s.perms.effectiveUntil(ctx, user.ID)
	if err != nil {
		return "", err
	}
	expiresAt := time.Now().Add(s.cfg.AccessTokenTTL)
	if until != nil && until.Before(expiresAt) {
		expiresAt = *until
	}
	claims := authmw.AccessClaims{
		RegisteredClaims: jwt.RegisteredClaims{
			Subject:   user.ID.String(),
			ExpiresAt: jwt.NewNumericDate(expiresAt),
		},
		Type: "access",
		Perm: perms.Encode(),
		PV:   version,
		PC:   s.perms.Catalog().Hash(),
		SID:  session.ID.String(),
	}
	if session.SudoUntil != nil && session.SudoUntil.After(time.Now()) {
		claims.SudoExp = session.SudoUntil.Unix()
	}
	token := jwt.NewWithClaims(jwt.SigningMethodHS256, claims)
	return token.SignedString([]byte(s.cfg.SecretKey))
}

// SendsEmail reports whether the API sends emails. With MAIL_PROVIDER=none it does
// not: addresses count as verified at once, and the routes that work through
// emailed links are not registered.
func (s *Service) SendsEmail() bool {
	return !s.cfg.NoMail
}

// Register membuat user baru di grup default dan mengirim link verifikasi ke
// emailnya di latar belakang. User dan keanggotaan grupnya disimpan dalam satu
// transaksi: bila salah satu gagal, tidak ada yang tersimpan, dan register yang
// diulang tidak mendapat 409. Email yang gagal terkirim hanya dicatat di log: user
// bisa meminta link baru lewat POST /v1/auth/verify-email/resend. Tanpa email
// (MAIL_PROVIDER=none) user langsung terverifikasi dan tidak ada yang dikirim.
func (s *Service) Register(ctx context.Context, email, password, name string) error {
	groups, err := s.perms.NewUserGroups(ctx, nil)
	if err != nil {
		return err
	}
	hashed, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		return err
	}
	user := &userrepo.User{
		Email:    email,
		Password: string(hashed),
		Name:     name,
	}
	if s.cfg.NoMail {
		now := time.Now()
		user.EmailVerifiedAt = &now
	}
	if err := s.users.Create(ctx, user, groups); err != nil {
		return err
	}
	s.audit.Record(ctx, "auth.register", user.ID, user.ID, map[string]any{"email": user.Email})
	if !s.cfg.NoMail {
		s.SendVerification(ctx, user)
	}
	return nil
}

// dummyPasswordHash dibandingkan saat email tidak terdaftar, agar login yang gagal
// memakan waktu yang sama baik akun itu ada maupun tidak.
var dummyPasswordHash, _ = bcrypt.GenerateFromPassword([]byte("dummy-password-for-timing"), bcrypt.DefaultCost)

// Login memvalidasi kredensial, membuat session, dan mengembalikan access token + refresh token.
// Email tidak terdaftar dan password salah sama-sama mengembalikan ErrInvalidCredentials;
// password benar tetapi email belum diverifikasi mengembalikan ErrEmailNotVerified.
// Setiap percobaan dihitung per email sebelum password diperiksa, juga untuk email
// yang tidak terdaftar: password salah pada percobaan ke-5 dalam 15 menit mengunci
// email itu selama 15 menit, dan percobaan paralel setelah yang ke-5 langsung
// ditolak. Selama terkunci hasilnya *LockedError, tanpa mencari user atau memeriksa
// password. Percobaan yang gagal saat mencari user di database tidak memeriksa
// password, jadi tidak dihitung. Password yang benar menghapus hitungannya, juga
// kalau email belum diverifikasi. Tanpa email (MAIL_PROVIDER=none) verifikasi tidak
// diperiksa.
//
// The audit log gets auth.login, auth.login_failed (with the email tried and the
// reason), or auth.login_locked (with the email tried). The account is the actor
// and target, also when the password was wrong; a locked attempt names none,
// because it does not look the account up.
func (s *Service) Login(ctx context.Context, email, password, deviceName, userAgent, ip string) (accessToken, refreshToken string, err error) {
	lockKey := userrepo.NormalizeEmail(email)
	locked := func(err error) (string, string, error) {
		s.audit.Record(ctx, "auth.login_locked", uuid.Nil, uuid.Nil, map[string]any{"email": lockKey})
		return "", "", err
	}
	if err := s.logins.check(ctx, lockKey); err != nil {
		return locked(err)
	}
	user, err := s.users.FindByEmail(ctx, email)
	if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		return "", "", err
	}
	attempt, err := s.logins.attempt(ctx, lockKey)
	if err != nil {
		return locked(err)
	}

	if user == nil {
		_ = bcrypt.CompareHashAndPassword(dummyPasswordHash, []byte(password))
		s.logins.fail(ctx, lockKey, attempt)
		s.audit.Record(ctx, "auth.login_failed", uuid.Nil, uuid.Nil, map[string]any{"email": lockKey, "reason": "unknown_email"})
		return "", "", ErrInvalidCredentials
	}

	if err := bcrypt.CompareHashAndPassword([]byte(user.Password), []byte(password)); err != nil {
		s.logins.fail(ctx, lockKey, attempt)
		s.audit.Record(ctx, "auth.login_failed", user.ID, user.ID, map[string]any{"email": lockKey, "reason": "wrong_password"})
		return "", "", ErrInvalidCredentials
	}
	s.logins.reset(ctx, lockKey)
	// Dicek setelah password, supaya tanpa password tidak ada yang tahu akun mana
	// yang sudah atau belum diverifikasi. Tanpa email tidak dicek sama sekali, supaya
	// user yang belum terverifikasi sebelum beralih ke MAIL_PROVIDER=none tetap bisa
	// login.
	if user.EmailVerifiedAt == nil && !s.cfg.NoMail {
		s.audit.Record(ctx, "auth.login_failed", user.ID, user.ID, map[string]any{"email": lockKey, "reason": "email_not_verified"})
		return "", "", ErrEmailNotVerified
	}

	refreshToken, tokenHash, err := newRefreshToken()
	if err != nil {
		return "", "", err
	}

	now := time.Now()
	absoluteExpiresAt := now.Add(s.cfg.RefreshTokenMaxLifetime)
	session := authrepo.Session{
		UserID:            user.ID,
		TokenHash:         tokenHash,
		DeviceName:        deviceName,
		UserAgent:         userAgent,
		IPAddress:         ip,
		ExpiresAt:         s.refreshExpiry(now, absoluteExpiresAt),
		AbsoluteExpiresAt: absoluteExpiresAt,
	}
	if err := s.sessions.CreateSession(ctx, &session); err != nil {
		return "", "", err
	}
	// The entry follows the stored session, even if making the token fails below.
	s.audit.Record(ctx, "auth.login", user.ID, user.ID, map[string]any{"session_id": session.ID})
	// Session sudah tersimpan: access token tetap diterbitkan walau batas waktu
	// request lewat, supaya tidak ada session yang tidak pernah sampai ke client.
	ctx, cancel := common.Detach(ctx)
	defer cancel()

	accessToken, err = s.generateAccessToken(ctx, user, &session)
	if err != nil {
		return "", "", err
	}
	return accessToken, refreshToken, nil
}

// newRefreshToken membuat refresh token acak (32 byte, base64url) beserta hash SHA-256
// yang disimpan di database. Token aslinya hanya dikirim ke client.
func newRefreshToken() (token, tokenHash string, err error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", "", err
	}
	token = base64.RawURLEncoding.EncodeToString(b)
	return token, hashRefreshToken(token), nil
}

func hashRefreshToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// refreshExpiry memperpanjang session sejauh RefreshTokenTTL dari now, tanpa
// melewati batas absolut sejak login.
func (s *Service) refreshExpiry(now, absoluteExpiresAt time.Time) time.Time {
	expiresAt := now.Add(s.cfg.RefreshTokenTTL)
	if expiresAt.After(absoluteExpiresAt) {
		return absoluteExpiresAt
	}
	return expiresAt
}

// Refresh memvalidasi refresh token, merotasinya, dan menerbitkan access token baru.
// Token lama langsung tidak berlaku; client wajib menyimpan refresh token yang baru.
// User yang emailnya belum diverifikasi mendapat ErrInvalidRefreshToken, kecuali
// tanpa email (MAIL_PROVIDER=none).
func (s *Service) Refresh(ctx context.Context, refreshToken string) (accessToken, newToken string, err error) {
	oldHash := hashRefreshToken(refreshToken)
	session, err := s.sessions.FindActiveSessionByTokenHash(ctx, oldHash)
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return "", "", ErrInvalidRefreshToken
	}
	if err != nil {
		return "", "", err
	}

	user, err := s.users.FindByID(ctx, session.UserID)
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return "", "", ErrInvalidRefreshToken
	}
	if err != nil {
		return "", "", err
	}
	// Email yang diganti admin belum diverifikasi: session lama tidak bisa
	// diperpanjang, sehingga client kembali ke login (403 email_not_verified).
	if user.EmailVerifiedAt == nil && !s.cfg.NoMail {
		return "", "", ErrInvalidRefreshToken
	}

	newToken, newHash, err := newRefreshToken()
	if err != nil {
		return "", "", err
	}
	rotated, err := s.sessions.RotateSession(ctx, session.ID, oldHash, newHash, s.refreshExpiry(time.Now(), session.AbsoluteExpiresAt))
	if err != nil {
		return "", "", err
	}
	if !rotated {
		// Refresh lain dengan token yang sama menang lebih dulu.
		return "", "", ErrInvalidRefreshToken
	}
	// Token lama sudah tidak berlaku: access token tetap diterbitkan walau batas
	// waktu request lewat, supaya client tidak kehilangan session-nya.
	ctx, cancel := common.Detach(ctx)
	defer cancel()

	accessToken, err = s.generateAccessToken(ctx, user, session)
	if err != nil {
		return "", "", err
	}
	return accessToken, newToken, nil
}

// Sudo mengonfirmasi password user untuk session tersebut. Selama SudoTTL, access
// token session ini (termasuk hasil refresh) boleh menjalankan aksi sensitif.
// Hasilnya access token baru beserta batas waktunya. Password salah mengembalikan
// ErrInvalidCredentials; session yang sudah berakhir ErrSessionEnded. Percobaan
// dihitung per user bersama ChangePassword, sebelum password diperiksa (kecuali
// yang gagal saat membaca user di database): password salah pada percobaan ke-5
// dalam 15 menit mengunci sudo selama 15 menit (*LockedError, password tidak
// diperiksa). Login dan session tidak terpengaruh.
// The audit log gets auth.sudo, auth.sudo_failed, or auth.sudo_locked, with the
// session.
func (s *Service) Sudo(ctx context.Context, userID, sessionID uuid.UUID, password string) (accessToken string, until time.Time, err error) {
	session := map[string]any{"session_id": sessionID}
	locked := func(err error) (string, time.Time, error) {
		s.audit.Record(ctx, "auth.sudo_locked", userID, userID, session)
		return "", time.Time{}, err
	}
	if err := s.sudos.check(ctx, userID.String()); err != nil {
		return locked(err)
	}
	user, err := s.users.FindByID(ctx, userID)
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return "", time.Time{}, ErrSessionEnded
	}
	if err != nil {
		return "", time.Time{}, err
	}
	attempt, err := s.sudos.attempt(ctx, userID.String())
	if err != nil {
		return locked(err)
	}
	if err := bcrypt.CompareHashAndPassword([]byte(user.Password), []byte(password)); err != nil {
		s.sudos.fail(ctx, userID.String(), attempt)
		s.audit.Record(ctx, "auth.sudo_failed", userID, userID, session)
		return "", time.Time{}, ErrInvalidCredentials
	}
	s.sudos.reset(ctx, userID.String())

	until = time.Now().Add(s.cfg.SudoTTL)
	ok, err := s.sessions.StartSudo(ctx, sessionID, userID, until)
	if err != nil {
		return "", time.Time{}, err
	}
	if !ok {
		return "", time.Time{}, ErrSessionEnded
	}
	// The sudo window is stored, and a refresh carries it on even if making the
	// token fails below: the entry follows it.
	s.audit.Record(ctx, "auth.sudo", userID, userID, session)
	accessToken, err = s.generateAccessToken(ctx, user, &authrepo.Session{ID: sessionID, SudoUntil: &until})
	if err != nil {
		return "", time.Time{}, err
	}
	return accessToken, until, nil
}

// Logout menghapus session milik refresh token tersebut. Token yang tidak dikenal
// tidak dianggap error, and leaves no audit entry.
func (s *Service) Logout(ctx context.Context, refreshToken string) error {
	session, err := s.sessions.DeleteSessionByTokenHash(ctx, hashRefreshToken(refreshToken))
	if err != nil || session == nil {
		return err
	}
	s.audit.Record(ctx, "auth.logout", session.UserID, session.UserID, map[string]any{"session_id": session.ID})
	return nil
}

// LogoutAll menghapus seluruh session milik user (keluar dari semua perangkat).
func (s *Service) LogoutAll(ctx context.Context, userID uuid.UUID) error {
	if err := s.sessions.DeleteSessionsByUser(ctx, userID); err != nil {
		return err
	}
	s.audit.Record(ctx, "auth.logout_all", userID, userID, nil)
	return nil
}

// RevokeDevice menghapus satu session milik user. gorm.ErrRecordNotFound berarti
// session tidak ada atau milik user lain.
func (s *Service) RevokeDevice(ctx context.Context, userID, sessionID uuid.UUID) error {
	if err := s.sessions.DeleteUserSession(ctx, sessionID, userID); err != nil {
		return err
	}
	s.audit.Record(ctx, "auth.device_revoked", userID, userID, map[string]any{"session_id": sessionID})
	return nil
}

// ListDevices mengembalikan daftar session aktif milik user.
func (s *Service) ListDevices(ctx context.Context, userID uuid.UUID) ([]authrepo.Session, error) {
	return s.sessions.FindActiveSessionsByUser(ctx, userID)
}

// ChangePassword memvalidasi password lama lalu menggantinya dengan yang baru.
// Kalau logoutAll true, semua session user (termasuk yang sedang dipakai) dicabut.
// Percobaan dihitung bersama Sudo, dan kunci sudo juga berlaku di sini (*LockedError).
// Because of that, a wrong or locked old password is recorded like a sudo attempt
// (auth.sudo_failed, auth.sudo_locked, with via: change_password); a change is
// auth.password_changed.
func (s *Service) ChangePassword(ctx context.Context, userID uuid.UUID, oldPassword, newPassword string, logoutAll bool) error {
	via := map[string]any{"via": "change_password"}
	locked := func(err error) error {
		s.audit.Record(ctx, "auth.sudo_locked", userID, userID, via)
		return err
	}
	if err := s.sudos.check(ctx, userID.String()); err != nil {
		return locked(err)
	}
	user, err := s.users.FindByID(ctx, userID)
	if err != nil {
		return err
	}
	attempt, err := s.sudos.attempt(ctx, userID.String())
	if err != nil {
		return locked(err)
	}

	if err := bcrypt.CompareHashAndPassword([]byte(user.Password), []byte(oldPassword)); err != nil {
		s.sudos.fail(ctx, userID.String(), attempt)
		s.audit.Record(ctx, "auth.sudo_failed", userID, userID, via)
		return ErrInvalidCredentials
	}
	s.sudos.reset(ctx, userID.String())

	hashed, err := bcrypt.GenerateFromPassword([]byte(newPassword), bcrypt.DefaultCost)
	if err != nil {
		return err
	}
	// Hanya password: menulis ulang seluruh baris akan membatalkan perubahan sejak
	// user dibaca, mis. email baru yang dikonfirmasi sementara itu.
	user.Password = string(hashed)
	if err := s.users.Update(ctx, user, "password"); err != nil {
		return err
	}
	s.audit.Record(ctx, "auth.password_changed", userID, userID, map[string]any{"logout_all": logoutAll})
	if logoutAll {
		// Password baru sudah tersimpan: session lama tetap dicabut walau batas
		// waktu request lewat.
		ctx, cancel := common.Detach(ctx)
		defer cancel()
		return s.sessions.DeleteSessionsByUser(ctx, userID)
	}
	return nil
}

// Me mengembalikan profil user berdasarkan id.
func (s *Service) Me(ctx context.Context, userID uuid.UUID) (*userrepo.User, error) {
	return s.users.FindByID(ctx, userID)
}
