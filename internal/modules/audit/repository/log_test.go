package repository

import (
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/alphanusa/public_jentera_be/core"
	"github.com/alphanusa/public_jentera_be/core/audit"
	"github.com/alphanusa/public_jentera_be/internal/common"
	"github.com/alphanusa/public_jentera_be/internal/common/pgtest"
	"github.com/alphanusa/public_jentera_be/internal/common/types"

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
func create(t *testing.T, repo *Repository, logs ...*audit.Log) {
	t.Helper()
	for _, l := range logs {
		if l.ID == uuid.Nil {
			l.ID = core.NewID()
		}
		if l.CreatedAt.IsZero() {
			l.CreatedAt = time.Now()
		}
		if l.Details == nil {
			l.Details = json.RawMessage(`{}`)
		}
		if err := repo.Create(t.Context(), l, nil); err != nil {
			t.Fatalf("create: %v", err)
		}
	}
}

// page lists one page of the entries that match filter, with the created_at range
// and the order that GET /v1/audit has.
func page(t *testing.T, repo *Repository, filter audit.Filter, query types.PaginationQuery) common.Page[audit.Log] {
	t.Helper()
	p, err := repo.Page(t.Context(), filter, &query)
	if err != nil {
		t.Fatalf("paginate: %v", err)
	}
	return p
}

func ids(logs []audit.Log) []uuid.UUID {
	out := make([]uuid.UUID, len(logs))
	for i, l := range logs {
		out[i] = l.ID
	}
	return out
}

func TestCreateAndReadBack(t *testing.T) {
	repo := New(pgtest.DB(t))
	actor := uuid.New()
	entry := &audit.Log{
		Action: uniqueAction(t), ActorID: &actor, IP: "198.51.100.7", UserAgent: "e2e-agent/1.0", RequestID: "req-1",
		Details: json.RawMessage(`{"email": "budi@example.com", "groups": [{"group_id": "g1", "expires_at": null}]}`),
	}
	create(t, repo, entry)

	got := page(t, repo, audit.Filter{Action: entry.Action}, types.PaginationQuery{}).Items
	if len(got) != 1 {
		t.Fatalf("read back %d entries, want 1", len(got))
	}
	e := got[0]
	// Postgres keeps created_at to the microsecond.
	if e.ID != entry.ID || e.ActorID == nil || *e.ActorID != actor || e.ServerID != nil ||
		e.IP != entry.IP || e.UserAgent != entry.UserAgent || e.RequestID != entry.RequestID || e.CreatedAt.Sub(entry.CreatedAt).Abs() >= time.Microsecond {
		t.Errorf("read back %+v, want %+v with no server", e, entry)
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
	logs := []*audit.Log{
		{Action: action, ActorID: &alice, ServerID: &bob, CreatedAt: base},
		{Action: action, ActorID: &bob, ServerID: &bob, CreatedAt: base.Add(time.Minute)},
		{Action: other, ActorID: &alice, ServerID: &alice, CreatedAt: base.Add(2 * time.Minute)},
		{Action: other, CreatedAt: base.Add(3 * time.Minute)}, // no actor or server
	}
	create(t, repo, logs...)
	stamp := func(d time.Duration) string { return base.Add(d).Format(time.RFC3339Nano) }

	for _, tc := range []struct {
		name   string
		filter audit.Filter
		query  types.PaginationQuery
		want   []int // indexes into logs, newest first
	}{
		{"actor", audit.Filter{ActorID: alice}, types.PaginationQuery{}, []int{2, 0}},
		{"server", audit.Filter{ServerID: bob}, types.PaginationQuery{}, []int{1, 0}},
		{"action", audit.Filter{Action: other}, types.PaginationQuery{}, []int{3, 2}},
		{"actor and server", audit.Filter{ActorID: alice, ServerID: bob}, types.PaginationQuery{}, []int{0}},
		{"actor and action", audit.Filter{ActorID: alice, Action: action}, types.PaginationQuery{}, []int{0}},
		{"nobody's", audit.Filter{ActorID: uuid.New()}, types.PaginationQuery{}, nil},
		// The range includes both ends.
		{"from a time", audit.Filter{Action: action}, types.PaginationQuery{FilterDateStart: stamp(time.Minute)}, []int{1}},
		{"until a time", audit.Filter{Action: other}, types.PaginationQuery{FilterDateEnd: stamp(2 * time.Minute)}, []int{2}},
		{"between", audit.Filter{ActorID: alice}, types.PaginationQuery{FilterDateStart: stamp(0), FilterDateEnd: stamp(time.Minute)}, []int{0}},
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
	older := &audit.Log{Action: action, CreatedAt: same.Add(-time.Second)}
	newer := &audit.Log{Action: action, CreatedAt: same.Add(time.Second)}
	tied := []*audit.Log{{Action: action, CreatedAt: same}, {Action: action, CreatedAt: same}, {Action: action, CreatedAt: same}}
	create(t, repo, append([]*audit.Log{older, newer}, tied...)...)

	var tiedIDs []uuid.UUID
	for _, l := range tied {
		tiedIDs = append(tiedIDs, l.ID)
	}
	// Postgres compares uuids byte by byte, as the strings compare.
	slices.SortFunc(tiedIDs, func(a, b uuid.UUID) int { return strings.Compare(b.String(), a.String()) })
	want := append(append([]uuid.UUID{newer.ID}, tiedIDs...), older.ID)
	if got := ids(page(t, repo, audit.Filter{Action: action}, types.PaginationQuery{}).Items); !slices.Equal(got, want) {
		t.Errorf("order = %v, want %v", got, want)
	}
}

func TestPagingBounds(t *testing.T) {
	repo := New(pgtest.DB(t))
	action := uniqueAction(t)
	base := at(-time.Hour)
	var all []uuid.UUID // newest first
	for i := range 5 {
		l := &audit.Log{Action: action, CreatedAt: base.Add(time.Duration(i) * time.Minute)}
		create(t, repo, l)
		all = append([]uuid.UUID{l.ID}, all...)
	}

	var seen []uuid.UUID
	for _, tc := range []struct{ page, count int }{{1, 2}, {2, 2}, {3, 1}, {4, 0}} {
		p := page(t, repo, audit.Filter{Action: action}, types.PaginationQuery{Page: tc.page, Size: 2})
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
		create(t, repo, &audit.Log{Action: action, CreatedAt: at(-25*time.Hour - time.Duration(i)*time.Hour)})
	}
	young := &audit.Log{Action: action, CreatedAt: at(-23 * time.Hour)}
	create(t, repo, young)

	n, err := repo.DeleteBefore(t.Context(), at(-24*time.Hour), 2)
	if err != nil {
		t.Fatal(err)
	}
	if n < 5 {
		t.Errorf("DeleteBefore = %d, want at least this test's 5 old entries, over several batches of 2", n)
	}
	if got := ids(page(t, repo, audit.Filter{Action: action}, types.PaginationQuery{}).Items); !slices.Equal(got, []uuid.UUID{young.ID}) {
		t.Errorf("entries left = %v, want only the young one %s", got, young.ID)
	}
}

func TestOfConnection(t *testing.T) {
	repo, id := New(pgtest.DB(t)), core.NewID()
	of := func(id uuid.UUID, age time.Duration) *audit.Log {
		return &audit.Log{Action: uniqueAction(t), CreatedAt: at(-age), Details: json.RawMessage(`{"connection": {"id": "` + id.String() + `", "name": "Claude"}}`)}
	}
	oldest, older, newest := of(id, 3*time.Hour), of(id, 2*time.Hour), of(id, time.Hour)
	create(t, repo, newest, oldest, older, of(core.NewID(), 0), &audit.Log{Action: uniqueAction(t)})

	logs, err := repo.OfConnection(t.Context(), id, 2)
	if err != nil {
		t.Fatal(err)
	}
	if got := ids(logs); !slices.Equal(got, []uuid.UUID{newest.ID, older.ID}) {
		t.Errorf("entries = %v, want the last two of the connection", got)
	}
}
