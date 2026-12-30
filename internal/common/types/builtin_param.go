package types

import "github.com/google/uuid"

type ParamId struct {
	Id uuid.UUID `uri:"id" validate:"required"`
}
