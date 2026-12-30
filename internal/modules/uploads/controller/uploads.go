package controller

import (
	"errors"

	"template/internal/common"
	"template/internal/common/types"
	authmw "template/internal/modules/auth/middleware"
	uploadsrepo "template/internal/modules/uploads/repository"
	"template/internal/modules/uploads/service"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
)

// InitiateBody adalah payload untuk memulai upload. Purpose menentukan batas ukuran dan
// content type yang diizinkan (lihat service.Purposes). content_type dibatasi sesuai
// kolomnya; filename paling banyak 255 byte, seperti nama file di kebanyakan sistem,
// sehingga object key tetap di bawah batas 1024 byte S3.
type InitiateBody struct {
	Filename    string `json:"filename" validate:"required,maxbytes=255"`
	ContentType string `json:"content_type" validate:"required,max=255"`
	Purpose     string `json:"purpose" validate:"required"`
	Size        int64  `json:"size" validate:"required,min=1"`
}

// SignBody meminta presigned URL untuk part-part tertentu (dipakai juga saat retry).
type SignBody struct {
	PartNumbers []int32 `json:"part_numbers" validate:"required,min=1,dive,min=1"`
}

// CompleteBody menyelesaikan multipart upload dengan daftar (partNumber, etag).
type CompleteBody struct {
	Parts []service.CompletedPart `json:"parts" validate:"omitempty,dive"`
}

var errorUploadHandler = common.ErrorHandler{
	RecordNotFound: &types.Response{
		Message: "Upload not found",
	},
}

// handleUploadError memetakan error service ke status HTTP: input salah 400,
// upload yang sudah selesai/gagal 409, storage belum dikonfigurasi 503, sisanya
// lewat error handler umum.
func handleUploadError(c fiber.Ctx, err error) error {
	switch {
	case errors.Is(err, service.ErrInvalidUpload):
		return c.Status(fiber.StatusBadRequest).JSON(types.Response{
			Message: "Invalid upload",
			Error:   err.Error(),
		})
	case errors.Is(err, service.ErrUploadNotPending):
		return c.Status(fiber.StatusConflict).JSON(types.Response{
			Message: "Upload is not pending",
			Error:   err.Error(),
		})
	case errors.Is(err, service.ErrStorageDisabled):
		return c.Status(fiber.StatusServiceUnavailable).JSON(types.Response{
			Message: "Uploads are disabled",
			Error:   "Object storage is not configured (S3_ENDPOINT is empty)",
		})
	}
	return errorUploadHandler.Handle(c, err)
}

// requireUserID mengambil userId dari context locals; menulis respons 500 bila gagal.
func requireUserID(c fiber.Ctx) (uuid.UUID, error) {
	userID, ok := c.Locals("userId").(uuid.UUID)
	if !ok {
		return uuid.Nil, c.Status(fiber.StatusInternalServerError).JSON(types.Response{
			Message: "Internal server error",
			Error:   "Failed to parse user ID",
		})
	}
	return userID, nil
}

// Register mendaftarkan seluruh route uploads pada router.
func Register(api fiber.Router, svc *service.Service, auth *authmw.Auth) {
	router := api.Group("/uploads")

	// Initiate: buat record + strategi upload (single/multipart).
	router.Post("/", auth.Authenticate(), func(c fiber.Ctx) error {
		userID, err := requireUserID(c)
		if err != nil {
			return err
		}
		var body InitiateBody
		if err := c.Bind().Body(&body); err != nil {
			return err
		}

		result, err := svc.Initiate(c.Context(), userID, body.Filename, body.ContentType, body.Purpose, body.Size)
		if err != nil {
			return handleUploadError(c, err)
		}

		return c.Status(fiber.StatusCreated).JSON(types.Response{
			Message: "Upload initiated",
			Data:    result,
		})
	})

	// Sign: presigned URL untuk part-part multipart (bisa dipanggil ulang saat retry).
	router.Post("/:id/sign", auth.Authenticate(), func(c fiber.Ctx) error {
		userID, err := requireUserID(c)
		if err != nil {
			return err
		}
		var params types.ParamId
		if err := c.Bind().URI(&params); err != nil {
			return err
		}
		var body SignBody
		if err := c.Bind().Body(&body); err != nil {
			return err
		}

		signed, err := svc.SignParts(c.Context(), params.Id, userID, body.PartNumbers)
		if err != nil {
			return handleUploadError(c, err)
		}

		return c.Status(fiber.StatusOK).JSON(types.Response{
			Message: "Parts signed",
			Data:    signed,
		})
	})

	// Complete: gabungkan part + tandai selesai.
	router.Post("/:id/complete", auth.Authenticate(), func(c fiber.Ctx) error {
		userID, err := requireUserID(c)
		if err != nil {
			return err
		}
		var params types.ParamId
		if err := c.Bind().URI(&params); err != nil {
			return err
		}
		var body CompleteBody
		if err := c.Bind().Body(&body); err != nil {
			return err
		}

		file, err := svc.Complete(c.Context(), params.Id, userID, body.Parts)
		if err != nil {
			return handleUploadError(c, err)
		}

		return c.Status(fiber.StatusOK).JSON(types.Response{
			Message: "Upload completed",
			Data:    file,
		})
	})

	// List: file milik user (paginated).
	router.Get("/", auth.Authenticate(), func(c fiber.Ctx) error {
		userID, err := requireUserID(c)
		if err != nil {
			return err
		}
		var queryParams types.PaginationQuery
		if err := c.Bind().Query(&queryParams); err != nil {
			return err
		}

		page, err := common.Paginate[uploadsrepo.File](c.Context(), svc.ListQuery(userID), &queryParams)
		if err != nil {
			return common.PageError(c, err)
		}
		return c.Status(fiber.StatusOK).JSON(types.Response{
			Message: "Success get data",
			Data:    page.Items,
			Meta:    page.Meta,
		})
	})

	// Detail + presigned GET download URL.
	router.Get("/:id", auth.Authenticate(), func(c fiber.Ctx) error {
		userID, err := requireUserID(c)
		if err != nil {
			return err
		}
		var params types.ParamId
		if err := c.Bind().URI(&params); err != nil {
			return err
		}

		url, file, err := svc.DownloadURL(c.Context(), params.Id, userID)
		if err != nil {
			return handleUploadError(c, err)
		}

		return c.Status(fiber.StatusOK).JSON(types.Response{
			Message: "Upload fetched",
			Data: fiber.Map{
				"file":         file,
				"download_url": url,
			},
		})
	})

	// Delete: batalkan/hapus objek + soft delete record.
	router.Delete("/:id", auth.Authenticate(), func(c fiber.Ctx) error {
		userID, err := requireUserID(c)
		if err != nil {
			return err
		}
		var params types.ParamId
		if err := c.Bind().URI(&params); err != nil {
			return err
		}

		if err := svc.Abort(c.Context(), params.Id, userID); err != nil {
			return handleUploadError(c, err)
		}

		return c.Status(fiber.StatusOK).JSON(types.Response{
			Message: "Upload deleted",
		})
	})
}
