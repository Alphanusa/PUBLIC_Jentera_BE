package controller

import (
	"slices"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"

	"github.com/alphanusa/public_jentera_be/internal/common/types"
	authmw "github.com/alphanusa/public_jentera_be/internal/modules/auth/middleware"
	"github.com/alphanusa/public_jentera_be/internal/modules/push/repository"
	"github.com/alphanusa/public_jentera_be/internal/modules/push/service"
)

type kinds struct {
	Kinds []string `json:"kinds" validate:"required,max=10,dive,oneof=approval agent_waiting agent_done agent_failed ai_login"`
}

// sorted returns the kinds, each once.
func (k kinds) sorted() []string {
	slices.Sort(k.Kinds)
	return slices.Compact(k.Kinds)
}

type subscribe struct {
	Endpoint string `json:"endpoint" validate:"required,max=2000"`
	Keys     struct {
		P256dh string `json:"p256dh" validate:"required,max=200"`
		Auth   string `json:"auth" validate:"required,max=100"`
	} `json:"keys"`
	Name string `json:"name" validate:"required,max=100"`
	kinds
}

type subscription struct {
	ID        uuid.UUID `json:"id"`
	Endpoint  string    `json:"endpoint"`
	Name      string    `json:"name"`
	Kinds     []string  `json:"kinds"`
	Current   bool      `json:"current"`
	CreatedAt time.Time `json:"created_at"`
}

func view(c fiber.Ctx, s *repository.Subscription) subscription {
	return subscription{s.ID, s.Endpoint, s.Name, s.Kinds, s.LoginID == authmw.Identity(c).LoginID, s.CreatedAt}
}

// Register registers the routes of notifications. Everyone manages their own devices.
func Register(api fiber.Router, svc *service.Service, auth *authmw.Auth) {
	api.Get("/push", auth.Login(), func(c fiber.Ctx) error {
		rows, err := svc.List(c.Context(), authmw.Identity(c).User.ID)
		if err != nil {
			return err
		}
		list := make([]subscription, len(rows))
		for i := range rows {
			list[i] = view(c, &rows[i])
		}
		return c.JSON(types.Response{Message: "Notifikasi", Data: fiber.Map{"public_key": svc.PublicKey(), "subscriptions": list}})
	})

	api.Post("/push/subscriptions", auth.Login(), func(c fiber.Ctx) error {
		var body subscribe
		if err := c.Bind().Body(&body); err != nil {
			return err
		}
		sub := &repository.Subscription{LoginID: authmw.Identity(c).LoginID, Endpoint: body.Endpoint, P256dh: body.Keys.P256dh, Auth: body.Keys.Auth,
			Name: body.Name, Kinds: body.sorted()}
		if err := svc.Subscribe(c.Context(), sub); err != nil {
			return err
		}
		return c.Status(fiber.StatusCreated).JSON(types.Response{Message: "Notifikasi menyala di perangkat ini", Data: view(c, sub)})
	})

	api.Patch("/push/subscriptions/:id", auth.Login(), types.WithID(func(c fiber.Ctx, p types.ParamId) (string, any, error) {
		var body kinds
		if err := c.Bind().Body(&body); err != nil {
			return "", nil, err
		}
		sub, err := svc.SetKinds(c.Context(), authmw.Identity(c).User.ID, p.Id, body.sorted())
		if err != nil {
			return "", nil, err
		}
		return "Pilihan notifikasi disimpan", view(c, sub), nil
	}))

	api.Delete("/push/subscriptions/:id", auth.Login(), types.WithID(func(c fiber.Ctx, p types.ParamId) (string, any, error) {
		return "Notifikasi di perangkat itu dimatikan", nil, svc.Unsubscribe(c.Context(), authmw.Identity(c).User.ID, p.Id)
	}))

	api.Post("/push/subscriptions/:id/test", auth.Login(), types.WithID(func(c fiber.Ctx, p types.ParamId) (string, any, error) {
		return "Notifikasi percobaan terkirim", nil, svc.Test(c.Context(), authmw.Identity(c).User.ID, p.Id)
	}))
}
