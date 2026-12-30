package repository

import (
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"template/internal/common"
	"template/internal/common/pgtest"
	"template/internal/common/types"

	"github.com/google/uuid"
)

// These tests run against PostgreSQL (see pgtest). Each uses an action of its own,
// so entries of other tests and other test binaries never match its filters.

// at returns now plus d, truncated to the microseconds Postgres keeps, so a time
// read back compares equal.
func at(d time.Duration) time.Time {
	return time.Now().Add(d).Truncate(time.Microsecond)
}

// uniqueAction returns an action no other test uses.
func uniqueAction(t *testing.T) string {
	return "test." + strings.ToLower(t.Name()) + "." + uuid.NewString()
}

// create saves the entries in order.
func create(t *testing.T, repo *Repository, logs ...*Log) {
	t.Helper()
	for _, l := range logs {
		if l.Details == nil {
			l.Details = json.RawMessage(`{}`)
		}
		if err := repo.Create(t.Context(), l); err != nil {
			t.Fatalf("create: %v", err)
		}
	}
}

// page lists one page of the entries that match filter, with the created_at range
// and the order that GET /v1/audit/logs adds through common.Paginate.
func page(t *testing.T, repo *Repository, filter Filter, query types.PaginationQuery) common.Page[Log] {
	t.Helper()
	p, err := common.Paginate[Log](t.Context(), repo.ListQuery(filter), &query)
	if err != nil {
		t.Fatalf("paginate: %v", err)
	}
	return p
}

func ids(logs []Log) []uuid.UUID {
	out := make([]uuid.UUID, len(logs))
	for i, l := range logs {
		out[i] = l.ID
	}
	return out
}

func TestCreateAndReadBack(t *testing.T) {
	repo := New(pgtest.DB(t))
	actor := uuid.New()
	entry := &Log{
		Action: uniqueAction(t), ActorID: &actor, IP: "198.51.100.7", UserAgent: "e2e-agent/1.0", RequestID: "req-1",
		Details: json.RawMessage(`{"email": "budi@example.com", "groups": [{"group_id": "g1", "expires_at": null}]}`),
	}
	create(t, repo, entry)
	if entry.ID.Version() != 7 || entry.CreatedAt.IsZero() {
		t.Errorf("created entry has id %s (version %d) and created_at %v, want a UUIDv7 and a time", entry.ID, entry.ID.Version(), entry.CreatedAt)
	}

	got := page(t, repo, Filter{Action: entry.Action}, types.PaginationQuery{}).Items
	if len(got) != 1 {
		t.Fatalf("read back %d entries, want 1", len(got))
	}
	e := got[0]
	// Postgres keeps created_at to the microsecond.
	if e.ID != entry.ID || e.ActorID == nil || *e.ActorID != actor || e.TargetID != nil ||
		e.IP != entry.IP || e.UserAgent != entry.UserAgent || e.RequestID != entry.RequestID || e.CreatedAt.Sub(entry.CreatedAt).Abs() >= time.Microsecond {
		t.Errorf("read back %+v, want %+v with no target", e, entry)
	}
	var want, stored any
	_ = json.Unmarshal(entry.Details, &want)
	if err := json.Unmarshal(e.Details, &stored); err != nil || !reflect.DeepEqual(stored, want) {
		t.Errorf("details = %s (%v), want %s", e.Details, err, entry.Details)
	}
}

func TestListFilters(t *testing.T) {
	repo := New(pgtest.DB(t))
	alice, bob := uuid.New(), uuid.New()
	action, other := uniqueAction(t), uniqueAction(t)
	base := at(-time.Hour)
	logs := []*Log{
		{Action: action, ActorID: &alice, TargetID: &bob, CreatedAt: base},
		{Action: action, ActorID: &bob, TargetID: &bob, CreatedAt: base.Add(time.Minute)},
		{Action: other, ActorID: &alice, TargetID: &alice, CreatedAt: base.Add(2 * time.Minute)},
		{Action: other, CreatedAt: base.Add(3 * time.Minute)}, // no actor or target
	}
	create(t, repo, logs...)
	stamp := func(d time.Duration) string { return base.Add(d).Format(time.RFC3339Nano) }

	for _, tc := range []struct {
		name   string
		filter Filter
		query  types.PaginationQuery
		want   []int // indexes into logs, newest first
	}{
		{"actor", Filter{ActorID: alice}, types.PaginationQuery{}, []int{2, 0}},
		{"target", Filter{TargetID: bob}, types.PaginationQuery{}, []int{1, 0}},
		{"action", Filter{Action: other}, types.PaginationQuery{}, []int{3, 2}},
		{"actor and target", Filter{ActorID: alice, TargetID: bob}, types.PaginationQuery{}, []int{0}},
		{"actor and action", Filter{ActorID: alice, Action: action}, types.PaginationQuery{}, []int{0}},
		{"nobody's", Filter{ActorID: uuid.New()}, types.PaginationQuery{}, nil},
		// The range includes both ends.
		{"from a time", Filter{Action: action}, types.PaginationQuery{FilterDateStart: stamp(time.Minute)}, []int{1}},
		{"until a time", Filter{Action: other}, types.PaginationQuery{FilterDateEnd: stamp(2 * time.Minute)}, []int{2}},
		{"between", Filter{ActorID: alice}, types.PaginationQuery{FilterDateStart: stamp(0), FilterDateEnd: stamp(time.Minute)}, []int{0}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var want []uuid.UUID
			for _, i := range tc.want {
				want = append(want, logs[i].ID)
			}
			p := page(t, repo, tc.filter, tc.query)
			if got := ids(p.Items); !slices.Equal(got, want) || p.Meta.TotalCount != len(want) {
				t.Errorf("listed %v (total %d), want %v", got, p.Meta.TotalCount, want)
			}
		})
	}
}

// Newest first; entries of the same instant come in descending id order, so a page
// boundary never shows one twice or skips one.
func TestNewestFirstWithTheIDBreakingTies(t *testing.T) {
	repo := New(pgtest.DB(t))
	action := uniqueAction(t)
	same := at(-time.Hour)
	older := &Log{Action: action, CreatedAt: same.Add(-time.Second)}
	newer := &Log{Action: action, CreatedAt: same.Add(time.Second)}
	tied := []*Log{{Action: action, CreatedAt: same}, {Action: action, CreatedAt: same}, {Action: action, CreatedAt: same}}
	create(t, repo, append([]*Log{older, newer}, tied...)...)

	var tiedIDs []uuid.UUID
	for _, l := range tied {
		tiedIDs = append(tiedIDs, l.ID)
	}
	// Postgres compares uuids byte by byte, as the strings compare.
	slices.SortFunc(tiedIDs, func(a, b uuid.UUID) int { return strings.Compare(b.String(), a.String()) })
	want := append(append([]uuid.UUID{newer.ID}, tiedIDs...), older.ID)
	if got := ids(page(t, repo, Filter{Action: action}, types.PaginationQuery{}).Items); !slices.Equal(got, want) {
		t.Errorf("order = %v, want %v", got, want)
	}
}

func TestPagingBounds(t *testing.T) {
	repo := New(pgtest.DB(t))
	action := uniqueAction(t)
	base := at(-time.Hour)
	var all []uuid.UUID // newest first
	for i := range 5 {
		l := &Log{Action: action, CreatedAt: base.Add(time.Duration(i) * time.Minute)}
		create(t, repo, l)
		all = append([]uuid.UUID{l.ID}, all...)
	}

	var seen []uuid.UUID
	for _, tc := range []struct{ page, count int }{{1, 2}, {2, 2}, {3, 1}, {4, 0}} {
		p := page(t, repo, Filter{Action: action}, types.PaginationQuery{Page: tc.page, Size: 2})
		want := types.PaginationMeta{TotalCount: 5, TotalPage: 3, Page: tc.page, Count: tc.count}
		if p.Meta != want || len(p.Items) != tc.count {
			t.Errorf("page %d: meta %+v with %d entries, want %+v", tc.page, p.Meta, len(p.Items), want)
		}
		seen = append(seen, ids(p.Items)...)
	}
	if !slices.Equal(seen, all) {
		t.Errorf("the pages together list %v, want each entry once, newest first: %v", seen, all)
	}
}

// The retention cleanup deletes the entries created before the cutoff, in
// batches until none is left, and keeps the younger ones.
func TestDeleteBefore(t *testing.T) {
	repo := New(pgtest.DB(t))
	action := uniqueAction(t)
	for i := range 5 {
		create(t, repo, &Log{Action: action, CreatedAt: at(-25*time.Hour - time.Duration(i)*time.Hour)})
	}
	young := &Log{Action: action, CreatedAt: at(-23 * time.Hour)}
	create(t, repo, young)

	n, err := repo.DeleteBefore(t.Context(), at(-24*time.Hour), 2)
	if err != nil {
		t.Fatal(err)
	}
	if n < 5 {
		t.Errorf("DeleteBefore = %d, want at least this test's 5 old entries, over several batches of 2", n)
	}
	if got := ids(page(t, repo, Filter{Action: action}, types.PaginationQuery{}).Items); !slices.Equal(got, []uuid.UUID{young.ID}) {
		t.Errorf("entries left = %v, want only the young one %s", got, young.ID)
	}
}
