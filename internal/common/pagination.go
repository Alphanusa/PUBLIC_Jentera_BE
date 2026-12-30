package common

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"template/internal/common/types"

	"github.com/gofiber/fiber/v3"
	"gorm.io/gorm"
)

// ValidationError reports request values that failed validation after binding,
// such as a filter date that does not parse. The
// controller answers it with 400 (see PageError).
type ValidationError struct {
	Errors []types.FieldError
}

func (e *ValidationError) Error() string {
	fields := make([]string, len(e.Errors))
	for i, fe := range e.Errors {
		fields[i] = fe.Field
	}
	return "invalid " + strings.Join(fields, ", ")
}

// PageError answers a Paginate error: 400 with the field list for a
// ValidationError, 500 for anything else.
func PageError(c fiber.Ctx, err error) error {
	var verr *ValidationError
	if errors.As(err, &verr) {
		return c.Status(fiber.StatusBadRequest).JSON(types.Response{
			Message: "Validation error",
			Errors:  verr.Errors,
		})
	}
	return InternalError(c, "Fetch failed", err)
}

// Page is one page of a list plus the metadata for the response's "meta".
type Page[T any] struct {
	Items []T
	Meta  types.PaginationMeta
}

const (
	defaultPageSize = 10
	maxPageSize     = 1000
)

// normalizePage applies the defaults: size 10 when unset, at most 1000, page 1 when unset.
func normalizePage(params types.PaginationQueryInterface) {
	if params.GetSize() <= 0 {
		params.SetSize(defaultPageSize)
	} else if params.GetSize() > maxPageSize {
		params.SetSize(maxPageSize)
	}
	if params.GetPage() <= 0 {
		params.SetPage(1)
	}
}

// pageError reports a page whose offset, (page-1)*size, does not fit in an int. A
// larger offset would wrap around, and GORM leaves a negative offset out, so the
// first page would come back. The error names the largest page that fits.
func pageError(page, size int) *types.FieldError {
	if page-1 <= math.MaxInt/size {
		return nil
	}
	// Only a size of 2 or more gets here, so the largest page fits in an int too.
	return &types.FieldError{Field: "page", Rule: "max", Param: strconv.Itoa(math.MaxInt/size + 1)}
}

func totalPages(count int64, size int) int {
	return int((count + int64(size) - 1) / int64(size))
}

// Paginate runs query for one page, newest first, with the optional created_at
// range from params. T is the row type; a smaller struct than the query's model
// (for example one with only id and name) makes GORM select only those columns.
// It does not touch the HTTP request: the controller writes the response. Both
// queries run with ctx.
func Paginate[T any](ctx context.Context, query *gorm.DB, params types.PaginationQueryInterface) (Page[T], error) {
	normalizePage(params)
	var invalid []types.FieldError
	if fe := pageError(params.GetPage(), params.GetSize()); fe != nil {
		invalid = append(invalid, *fe)
	}
	offset := (params.GetPage() - 1) * params.GetSize()

	// Filter by date range if provided. A value that does not parse is an error,
	// not a filter to skip: a raw "+" in "+07:00" arrives as a space, and silently
	// returning every row would hide that bug in the client.
	for _, f := range []struct {
		field, value, op string
	}{
		{"filter_date_start", params.GetFilterDateStart(), ">="},
		{"filter_date_end", params.GetFilterDateEnd(), "<="},
	} {
		if f.value == "" {
			continue
		}
		t, err := parseFlexibleDate(f.value)
		if err != nil {
			invalid = append(invalid, types.FieldError{Field: f.field, Rule: "datetime"})
			continue
		}
		query = query.Where("created_at "+f.op+" ?", t)
	}
	if len(invalid) > 0 {
		return Page[T]{}, &ValidationError{Errors: invalid}
	}

	// Newest first. id breaks ties between rows with the same created_at, so a row
	// never shows up on two pages or on none.
	query = query.WithContext(ctx).Order("created_at DESC").Order("id DESC")

	var totalCount int64
	if err := query.Count(&totalCount).Error; err != nil {
		return Page[T]{}, fmt.Errorf("count: %w", err)
	}

	items := []T{}
	if err := query.Limit(params.GetSize()).Offset(offset).Find(&items).Error; err != nil {
		return Page[T]{}, fmt.Errorf("fetch: %w", err)
	}

	return Page[T]{
		Items: items,
		Meta: types.PaginationMeta{
			TotalCount: int(totalCount),
			TotalPage:  totalPages(totalCount, params.GetSize()),
			Page:       params.GetPage(),
			Count:      len(items),
		},
	}, nil
}

// parseFlexibleDate parses a filter date in one of these forms:
//   - RFC 3339, with "Z" or an offset and with or without fractional seconds:
//     "2006-01-02T15:04:05Z", "2006-01-02T15:04:05.000Z" (JavaScript's
//     toISOString), "2006-01-02T15:04:05+07:00";
//   - a date and time without a zone, read as UTC: "2006-01-02T15:04:05";
//   - a date only, read as the start of that day in UTC: "2006-01-02".
//
// When parsing, time.RFC3339Nano takes any number of fractional digits or none,
// so it also covers time.RFC3339 and "2006-01-02T15:04:05Z".
func parseFlexibleDate(s string) (time.Time, error) {
	for _, layout := range []string{
		time.RFC3339Nano,
		// Covered by RFC3339Nano too, except that Go reads a sign in its
		// three-character fraction (".+12Z" is 12 ms); kept so that the accepted
		// inputs stay exactly the same.
		"2006-01-02T15:04:05.000Z",
		"2006-01-02T15:04:05",
		time.DateOnly,
	} {
		if t, err := time.Parse(layout, s); err == nil {
			return t, nil
		}
	}
	return time.Time{}, fmt.Errorf("unsupported date format: %s", s)
}
