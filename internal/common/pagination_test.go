package common

import (
	"context"
	"errors"
	"math"
	"math/big"
	"strconv"
	"testing"
	"time"

	"github.com/alphanusa/public_jentera_be/internal/common/types"
)

func TestNormalizePage(t *testing.T) {
	for _, tc := range []struct{ page, size, wantPage, wantSize int }{
		{0, 0, 1, 10},
		{-3, -1, 1, 10},
		{2, 25, 2, 25},
		{1, 5000, 1, 1000},
	} {
		q := &types.PaginationQuery{Page: tc.page, Size: tc.size}
		normalizePage(q)
		if q.Page != tc.wantPage || q.Size != tc.wantSize {
			t.Errorf("page=%d size=%d -> page=%d size=%d, want %d/%d", tc.page, tc.size, q.Page, q.Size, tc.wantPage, tc.wantSize)
		}
	}
}

func TestTotalPages(t *testing.T) {
	for _, tc := range []struct {
		count int64
		size  int
		want  int
	}{{0, 10, 0}, {1, 10, 1}, {10, 10, 1}, {11, 10, 2}, {1001, 1000, 2}} {
		if got := totalPages(tc.count, tc.size); got != tc.want {
			t.Errorf("totalPages(%d, %d) = %d, want %d", tc.count, tc.size, got, tc.want)
		}
	}
}

func TestPaginateRejectsUnparsableDates(t *testing.T) {
	// A raw "+" in a query string arrives as a space.
	q := &types.PaginationQuery{FilterDateStart: "2026-10-31T00:00:00 07:00", FilterDateEnd: "yesterday"}
	_, err := Paginate[struct{}](context.Background(), nil, q)

	var verr *ValidationError
	if !errors.As(err, &verr) || len(verr.Errors) != 2 {
		t.Fatalf("err = %v, want a ValidationError for both fields", err)
	}
	if verr.Errors[0] != (types.FieldError{Field: "filter_date_start", Rule: "datetime"}) ||
		verr.Errors[1] != (types.FieldError{Field: "filter_date_end", Rule: "datetime"}) {
		t.Errorf("errors = %+v", verr.Errors)
	}
}

// The largest page whose offset, (page-1)*size, fits in an int is accepted, and
// the next one is refused with that page as the limit. With size 1 every page fits.
func TestPageErrorAtTheLargestOffset(t *testing.T) {
	maxInt := big.NewInt(math.MaxInt)
	offset := func(page, size int) *big.Int {
		return new(big.Int).Mul(big.NewInt(int64(page)-1), big.NewInt(int64(size)))
	}
	for _, size := range []int{1, 2, 10, maxPageSize} {
		last := math.MaxInt
		if size > 1 {
			last = math.MaxInt/size + 1
			if offset(last+1, size).Cmp(maxInt) <= 0 {
				t.Fatalf("size %d: the offset of page %d fits, so %d is not the largest page", size, last+1, last)
			}
		}
		if offset(last, size).Cmp(maxInt) > 0 {
			t.Fatalf("size %d: the offset of page %d does not fit", size, last)
		}

		if fe := pageError(last, size); fe != nil {
			t.Errorf("size %d: page %d refused with %+v, want it accepted", size, last, *fe)
		}
		if size == 1 {
			continue
		}
		want := types.FieldError{Field: "page", Rule: "max", Param: strconv.Itoa(last)}
		if fe := pageError(last+1, size); fe == nil || *fe != want {
			t.Errorf("size %d: page %d -> %v, want %+v", size, last+1, fe, want)
		}
	}
}

// Paginate answers such a page with a ValidationError before it runs any query.
func TestPaginateRejectsAPageWhoseOffsetOverflows(t *testing.T) {
	q := &types.PaginationQuery{Page: math.MaxInt, Size: 1000}
	_, err := Paginate[struct{}](context.Background(), nil, q)

	want := types.FieldError{Field: "page", Rule: "max", Param: strconv.Itoa(math.MaxInt/1000 + 1)}
	var verr *ValidationError
	if !errors.As(err, &verr) || len(verr.Errors) != 1 || verr.Errors[0] != want {
		t.Errorf("err = %v, want a ValidationError with %+v", err, want)
	}
}

// TestParseFlexibleDateAcceptsWhatTheOldLayoutsDid shows that dropping the layouts
// time.RFC3339Nano already covers changed nothing: every input, including what
// each old layout formats, gives the same result as trying the old layouts in turn.
func TestParseFlexibleDateAcceptsWhatTheOldLayoutsDid(t *testing.T) {
	oldLayouts := []string{
		time.RFC3339Nano,
		time.RFC3339,
		"2006-01-02T15:04:05.000Z",
		"2006-01-02T15:04:05Z",
		"2006-01-02T15:04:05",
		"2006-01-02",
	}
	oldParse := func(s string) (time.Time, bool) {
		for _, layout := range oldLayouts {
			if t, err := time.Parse(layout, s); err == nil {
				return t, true
			}
		}
		return time.Time{}, false
	}

	inputs := []string{
		"2024-01-15T10:30:00,123Z",        // comma before the fraction
		"2024-01-15T10:30:00.1234567891Z", // more than nine digits
		"2024-01-15T10:30:00.5-03:30",
		"2024-01-15T10:30:00.123",   // fraction without a zone
		"2024-01-15T1:30:00Z",       // one-digit hour
		"2024-01-15T10:30:00.Z",     // dot without digits
		"2024-01-15T10:30:00.+12Z",  // a sign in the fraction: only the fixed-width layout reads it
		"2024-01-15T10:30:00 07:00", // a raw "+" arrives as a space
		"2024-01-15T10:30:00+0700",
		"2024-01-15t10:30:00z",
		"2024-01-15T24:00:00Z",
		"2024-01-15T10:30:60Z",
		"2024-02-30T10:00:00Z",
		"2024-01-15 10:30:00",
		"20240115",
		"yesterday",
		"",
	}
	local := time.FixedZone("WIB", 7*60*60)
	for _, layout := range oldLayouts {
		for _, at := range []time.Time{
			time.Date(2024, 1, 15, 10, 30, 0, 0, time.UTC),
			time.Date(2024, 1, 15, 10, 30, 0, 123_000_000, time.UTC),
			time.Date(2024, 1, 15, 10, 30, 0, 123_456_789, local),
			time.Date(1999, 12, 31, 23, 59, 59, 999_999_999, time.FixedZone("", -(3*60+30)*60)),
		} {
			inputs = append(inputs, at.Format(layout))
		}
	}

	for _, s := range inputs {
		want, wantOK := oldParse(s)
		got, err := parseFlexibleDate(s)
		_, gotOffset := got.Zone()
		_, wantOffset := want.Zone()
		if (err == nil) != wantOK || !got.Equal(want) || gotOffset != wantOffset {
			t.Errorf("parseFlexibleDate(%q) = %v, %v; the old layouts gave %v, ok=%v", s, got, err, want, wantOK)
		}
	}
}
