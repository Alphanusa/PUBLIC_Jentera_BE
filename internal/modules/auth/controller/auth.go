package controller

import (
	"errors"
	"strconv"
	"time"

	"template/internal/common"
	commonmw "template/internal/common/middleware"
	"template/internal/common/types"
	authmw "template/internal/modules/auth/middleware"
	"template/internal/modules/auth/service"
	userrepo "template/internal/modules/user/repository"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
)

// PostBodyRegister: password paling banyak 72 byte, batas bcrypt.
type PostBodyRegister struct {
	Email    string `json:"email" validate:"required,email,max=100"`
	Password string `json:"password" validate:"required,min=8,maxbytes=72"`
	Name     string `json:"name" validate:"required,max=100"`
}

// PostBodyVerifyEmail: token dari link verifikasi (FRONTEND_URL/verify-email?token=...)
// atau dari link konfirmasi email baru (FRONTEND_URL/confirm-email?token=...).
type PostBodyVerifyEmail struct {
	Token string `json:"token" validate:"required"`
}

// PostBodyEmail: email tujuan link baru (resend verifikasi, lupa password, ganti email).
type PostBodyEmail struct {
	Email string `json:"email" validate:"required,email,max=100"`
}

type PostBodyLogin struct {
	Email      string `json:"email" validate:"required,email"`
	Password   string `json:"password" validate:"required,min=8"`
	DeviceName string `json:"device_name" validate:"max=255"`
}

type PostBodyRefresh struct {
	RefreshToken string `json:"refresh_token" validate:"required"`
}

type PostBodyLogout struct {
	RefreshToken string `json:"refresh_token" validate:"required"`
}

type PostBodyChangePassword struct {
	OldPassword string `json:"old_password" validate:"required,min=8"`
	NewPassword string `json:"new_password" validate:"required,min=8,maxbytes=72"`
}

// Me is the logged-in user with the permission nodes their access token allows,
// so a client can show or hide actions.
type Me struct {
	*userrepo.User
	Permissions []string `json:"permissions"`
}

// PostBodySudo: password user yang sedang login.
type PostBodySudo struct {
	Password string `json:"password" validate:"required"`
}

// PostBodyResetPassword: token dari link reset password dan password baru, dengan
// aturan yang sama seperti register dan change-password.
type PostBodyResetPassword struct {
	Token    string `json:"token" validate:"required"`
	Password string `json:"password" validate:"required,min=8,maxbytes=72"`
}

// QueryChangePassword: ?logout=true mencabut semua session user setelah password diganti.
type QueryChangePassword struct {
	Logout bool `query:"logout"`
}

// requireUserID mengambil userId dari context locals; menulis respons 500 bila gagal.
func requireUserID(c fiber.Ctx) (uuid.UUID, error) {
	userId, ok := c.Locals("userId").(uuid.UUID)
	if !ok {
		return uuid.Nil, c.Status(fiber.StatusInternalServerError).JSON(types.Response{
			Message: "Internal server error",
			Error:   "Failed to parse user ID",
		})
	}
	return userId, nil
}

// locked menjawab 429 dengan error code dan header Retry-After (detik) selama
// login atau sudo terkunci karena terlalu banyak password salah.
func locked(c fiber.Ctx, lerr *service.LockedError, message, code string) error {
	c.Set(fiber.HeaderRetryAfter, strconv.FormatInt(int64(lerr.RetryAfter/time.Second), 10))
	return c.Status(fiber.StatusTooManyRequests).JSON(types.Response{
		Message: message,
		Error:   code,
	})
}

// errorEmailTakenHandler menjawab 409 bila email baru sudah dipakai user aktif lain.
var errorEmailTakenHandler = common.ErrorHandler{
	DuplicateKey: &types.Response{
		Message: "Change email failed",
		Error:   "Email already registered",
	},
}

// Register mendaftarkan seluruh route auth pada router.
func Register(api fiber.Router, svc *service.Service, perms *service.Permissions, auth *authmw.Auth, cache common.CacheProvider, allowRegister bool) {
	router := api.Group("/auth")
	registerPermissions(router, perms, auth)

	authLimiter := commonmw.RateLimiter(commonmw.RateLimiterConfig{
		Cache:  cache,
		Max:    10,
		Window: 1 * time.Minute,
		KeyGenerator: func(c fiber.Ctx) string {
			return c.IP() + ":auth"
		},
	})

	// Register publik mati secara default: respons 409 untuk email yang sudah ada
	// memberi tahu siapa pun email mana yang punya akun. Aktifkan lewat AUTH_ALLOW_REGISTER=true.
	if allowRegister {
		router.Post("/register", authLimiter, func(c fiber.Ctx) error {
			var body PostBodyRegister
			if err := c.Bind().Body(&body); err != nil {
				return err
			}

			if err := svc.Register(c.Context(), body.Email, body.Password, body.Name); err != nil {
				errorHandler := common.ErrorHandler{
					DuplicateKey: &types.Response{
						Message: "Register failed",
						Error:   "Email already registered",
					},
				}
				return errorHandler.HandleWithDefaultMessage(c, err, "Register failed")
			}

			return c.Status(fiber.StatusCreated).JSON(types.Response{
				Message: "Register success",
			})
		})
	}

	// Tanpa email (MAIL_PROVIDER=none) route yang bekerja lewat link di email tidak
	// didaftarkan (404), seperti register yang dimatikan.
	sendsEmail := svc.SendsEmail()

	if sendsEmail {
		// Verifikasi email tetap ada walau register publik mati: user yang dibuat admin
		// juga menerima link verifikasi.
		router.Post("/verify-email", authLimiter, func(c fiber.Ctx) error {
			var body PostBodyVerifyEmail
			if err := c.Bind().Body(&body); err != nil {
				return err
			}

			if err := svc.VerifyEmail(c.Context(), body.Token); err != nil {
				if errors.Is(err, service.ErrInvalidToken) {
					return c.Status(fiber.StatusBadRequest).JSON(types.Response{
						Message: "Invalid or expired link",
						Error:   "invalid_token",
					})
				}
				return common.InternalError(c, "Verify email failed", err)
			}

			return c.Status(fiber.StatusOK).JSON(types.Response{
				Message: "Email verified",
			})
		})

		// Jawabannya selalu sama, terdaftar atau tidak emailnya, sudah atau belum
		// diverifikasi; link baru hanya dikirim ke akun yang belum diverifikasi.
		router.Post("/verify-email/resend", authLimiter, func(c fiber.Ctx) error {
			var body PostBodyEmail
			if err := c.Bind().Body(&body); err != nil {
				return err
			}

			svc.ResendVerification(c.Context(), body.Email)

			return c.Status(fiber.StatusAccepted).JSON(types.Response{
				Message: "If the email belongs to an unverified account, a new link is on its way",
			})
		})
	}

	router.Post("/login", authLimiter, func(c fiber.Ctx) error {
		var body PostBodyLogin
		if err := c.Bind().Body(&body); err != nil {
			return err
		}

		accessToken, refreshToken, err := svc.Login(c.Context(), body.Email, body.Password, body.DeviceName, c.Get("User-Agent"), c.IP())
		if err != nil {
			// Email tidak terdaftar dan password salah dijawab sama: 401.
			if errors.Is(err, service.ErrInvalidCredentials) {
				return c.Status(fiber.StatusUnauthorized).JSON(types.Response{
					Message: "Login failed",
					Error:   "Invalid credentials",
				})
			}
			if errors.Is(err, service.ErrEmailNotVerified) {
				return c.Status(fiber.StatusForbidden).JSON(types.Response{
					Message: "Verify your email address to log in",
					Error:   "email_not_verified",
				})
			}
			// Juga untuk email yang tidak terdaftar, supaya tidak membocorkan akun.
			var lerr *service.LockedError
			if errors.As(err, &lerr) {
				return locked(c, lerr, "Too many failed logins, try again later", "account_locked")
			}
			return common.InternalError(c, "Login failed", err)
		}

		return c.Status(fiber.StatusOK).JSON(types.Response{
			Message: "Login success",
			Data: map[string]string{
				"access_token":  accessToken,
				"refresh_token": refreshToken,
			},
		})
	})

	router.Post("/refresh", func(c fiber.Ctx) error {
		var body PostBodyRefresh
		if err := c.Bind().Body(&body); err != nil {
			return err
		}

		// Refresh token dirotasi: token lama langsung mati, client wajib menyimpan yang baru.
		accessToken, refreshToken, err := svc.Refresh(c.Context(), body.RefreshToken)
		if err != nil {
			if errors.Is(err, service.ErrInvalidRefreshToken) {
				return c.Status(fiber.StatusUnauthorized).JSON(types.Response{
					Message: "Refresh failed",
					Error:   "Invalid or expired refresh token",
				})
			}
			return common.InternalError(c, "Refresh failed", err)
		}

		return c.Status(fiber.StatusOK).JSON(types.Response{
			Message: "Refresh success",
			Data: map[string]string{
				"access_token":  accessToken,
				"refresh_token": refreshToken,
			},
		})
	})

	router.Post("/logout", func(c fiber.Ctx) error {
		var body PostBodyLogout
		if err := c.Bind().Body(&body); err != nil {
			return err
		}

		if err := svc.Logout(c.Context(), body.RefreshToken); err != nil {
			return common.InternalError(c, "Logout failed", err)
		}

		return c.Status(fiber.StatusOK).JSON(types.Response{
			Message: "Logout success",
		})
	})

	// Keluar dari semua perangkat, termasuk yang sedang dipakai.
	router.Post("/logout-all", auth.Authenticate(), auth.RequireSudo(), func(c fiber.Ctx) error {
		userId, err := requireUserID(c)
		if err != nil {
			return err
		}

		if err := svc.LogoutAll(c.Context(), userId); err != nil {
			return common.InternalError(c, "Logout all failed", err)
		}

		return c.Status(fiber.StatusOK).JSON(types.Response{
			Message: "Logout all success",
		})
	})

	// Sudo: konfirmasi password untuk aksi sensitif. Tidak memberi izin apa pun;
	// aksi yang wajib sudo tetap memeriksa permission-nya. Password salah dibatasi
	// per user oleh kunci sudo di service.
	router.Post("/sudo", auth.Authenticate(), func(c fiber.Ctx) error {
		var body PostBodySudo
		if err := c.Bind().Body(&body); err != nil {
			return err
		}
		userId, err := requireUserID(c)
		if err != nil {
			return err
		}

		accessToken, until, err := svc.Sudo(c.Context(), userId, authmw.SessionID(c), body.Password)
		var lerr *service.LockedError
		switch {
		case errors.As(err, &lerr):
			return locked(c, lerr, "Too many wrong passwords, try again later", "sudo_locked")
		case errors.Is(err, service.ErrInvalidCredentials):
			return c.Status(fiber.StatusUnauthorized).JSON(types.Response{
				Message: "Sudo failed",
				Error:   "Invalid credentials",
			})
		case errors.Is(err, service.ErrSessionEnded):
			return c.Status(fiber.StatusUnauthorized).JSON(types.Response{
				Message: "Sudo failed",
				Error:   "Session ended",
			})
		case err != nil:
			return common.InternalError(c, "Sudo failed", err)
		}

		return c.Status(fiber.StatusOK).JSON(types.Response{
			Message: "Sudo success",
			Data: fiber.Map{
				"access_token":    accessToken,
				"sudo_expires_at": until,
			},
		})
	})

	// Admin membuka kunci login (email user saat ini) dan kunci sudo seorang user,
	// dengan aturan yang sama seperti mengganti password user lain: caller wajib
	// memiliki semua permission user itu.
	router.Delete("/users/:id/lockout", auth.Authenticate(), auth.Require("auth.user.update"), auth.RequireSudo(), func(c fiber.Ctx) error {
		var params types.ParamId
		if err := c.Bind().URI(&params); err != nil {
			return err
		}

		if err := svc.Unlock(c.Context(), authmw.Permissions(c), params.Id); err != nil {
			return errorUserAccessHandler.Handle(c, err)
		}

		return c.Status(fiber.StatusOK).JSON(types.Response{
			Message: "Unlock success",
		})
	})

	// Cabut satu perangkat (session) milik user yang sedang login.
	router.Delete("/devices/:id", auth.Authenticate(), func(c fiber.Ctx) error {
		userId, err := requireUserID(c)
		if err != nil {
			return err
		}
		var params types.ParamId
		if err := c.Bind().URI(&params); err != nil {
			return err
		}

		if err := svc.RevokeDevice(c.Context(), userId, params.Id); err != nil {
			errorHandler := common.ErrorHandler{
				RecordNotFound: &types.Response{
					Message: "Device not found",
				},
			}
			return errorHandler.HandleWithDefaultMessage(c, err, "Revoke device failed")
		}

		return c.Status(fiber.StatusOK).JSON(types.Response{
			Message: "Revoke device success",
		})
	})

	router.Get("/devices", auth.Authenticate(), func(c fiber.Ctx) error {
		userId, err := requireUserID(c)
		if err != nil {
			return err
		}

		sessions, err := svc.ListDevices(c.Context(), userId)
		if err != nil {
			return common.NewErrorHandler().HandleWithDefaultMessage(c, err, "Get devices failed")
		}

		return c.Status(fiber.StatusOK).JSON(types.Response{
			Message: "Get devices success",
			Data:    sessions,
		})
	})

	router.Put("/change-password", auth.Authenticate(), func(c fiber.Ctx) error {
		var body PostBodyChangePassword
		if err := c.Bind().Body(&body); err != nil {
			return err
		}
		var query QueryChangePassword
		if err := c.Bind().Query(&query); err != nil {
			return err
		}

		userId, err := requireUserID(c)
		if err != nil {
			return err
		}

		if err := svc.ChangePassword(c.Context(), userId, body.OldPassword, body.NewPassword, query.Logout); err != nil {
			// Password lama yang salah ikut dihitung untuk kunci sudo.
			var lerr *service.LockedError
			if errors.As(err, &lerr) {
				return locked(c, lerr, "Too many wrong passwords, try again later", "sudo_locked")
			}
			if errors.Is(err, service.ErrInvalidCredentials) {
				return c.Status(fiber.StatusUnauthorized).JSON(types.Response{
					Message: "Change password failed",
					Error:   "Invalid credentials",
				})
			}
			errorHandler := common.ErrorHandler{
				RecordNotFound: &types.Response{
					Message: "Change password failed",
					Error:   "Invalid credentials",
				},
			}
			return errorHandler.HandleWithDefaultMessage(c, err, "Change password failed")
		}

		return c.Status(fiber.StatusOK).JSON(types.Response{
			Message: "Change password success",
		})
	})

	// Ganti email sendiri: link konfirmasi dikirim ke alamat baru dan pemberitahuan
	// ke alamat lama. Email baru berlaku setelah link dibuka (confirm-email), atau
	// langsung bila API berjalan tanpa email. The link ends with the session that
	// asked for it.
	router.Post("/change-email", auth.Authenticate(), auth.RequireSudo(), func(c fiber.Ctx) error {
		var body PostBodyEmail
		if err := c.Bind().Body(&body); err != nil {
			return err
		}
		userId, err := requireUserID(c)
		if err != nil {
			return err
		}

		changed, err := svc.ChangeEmail(c.Context(), userId, authmw.SessionID(c), body.Email)
		if err != nil {
			return errorEmailTakenHandler.HandleWithDefaultMessage(c, err, "Change email failed")
		}

		// Tanpa email, email langsung berganti.
		if changed {
			return c.Status(fiber.StatusOK).JSON(types.Response{
				Message: "Email changed",
			})
		}
		return c.Status(fiber.StatusAccepted).JSON(types.Response{
			Message: "A link to confirm the new email address is on its way",
		})
	})

	if sendsEmail {
		// Jawabannya selalu sama, terdaftar atau tidak emailnya.
		router.Post("/forgot-password", authLimiter, func(c fiber.Ctx) error {
			var body PostBodyEmail
			if err := c.Bind().Body(&body); err != nil {
				return err
			}

			svc.ForgotPassword(c.Context(), body.Email)

			return c.Status(fiber.StatusAccepted).JSON(types.Response{
				Message: "If the email belongs to an account, a reset link is on its way",
			})
		})

		// Password baru, email terverifikasi, dan semua session user dicabut.
		router.Post("/reset-password", authLimiter, func(c fiber.Ctx) error {
			var body PostBodyResetPassword
			if err := c.Bind().Body(&body); err != nil {
				return err
			}

			if err := svc.ResetPassword(c.Context(), body.Token, body.Password); err != nil {
				if errors.Is(err, service.ErrInvalidToken) {
					return c.Status(fiber.StatusBadRequest).JSON(types.Response{
						Message: "Invalid or expired link",
						Error:   "invalid_token",
					})
				}
				return common.InternalError(c, "Reset password failed", err)
			}

			return c.Status(fiber.StatusOK).JSON(types.Response{
				Message: "Reset password success",
			})
		})

		// Email baru dari change-email berlaku dan terverifikasi; session user tetap hidup.
		router.Post("/confirm-email", authLimiter, func(c fiber.Ctx) error {
			var body PostBodyVerifyEmail
			if err := c.Bind().Body(&body); err != nil {
				return err
			}

			if err := svc.ConfirmEmail(c.Context(), body.Token); err != nil {
				if errors.Is(err, service.ErrInvalidToken) {
					return c.Status(fiber.StatusBadRequest).JSON(types.Response{
						Message: "Invalid or expired link",
						Error:   "invalid_token",
					})
				}
				return errorEmailTakenHandler.HandleWithDefaultMessage(c, err, "Confirm email failed")
			}

			return c.Status(fiber.StatusOK).JSON(types.Response{
				Message: "Email changed",
			})
		})
	}

	router.Get("/me", auth.Authenticate(), func(c fiber.Ctx) error {
		userId, err := requireUserID(c)
		if err != nil {
			return err
		}

		user, err := svc.Me(c.Context(), userId)
		if err != nil {
			return common.NewErrorHandler().Handle(c, err)
		}

		return c.Status(fiber.StatusOK).JSON(types.Response{
			Message: "Get user success",
			Data:    Me{User: user, Permissions: authmw.Permissions(c).Names()},
		})
	})
}
