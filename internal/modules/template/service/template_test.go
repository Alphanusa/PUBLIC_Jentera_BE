package service

import (
	"context"
	"errors"
	"testing"

	repository "template/internal/modules/template/repository"

	"github.com/google/uuid"
	"gorm.io/gorm"
)

// Service tests run without a database: the service only sees the Repository and
// Publisher interfaces, so these fakes stand in for Postgres and Centrifugo.
// Behaviour against the real database is covered by the repository test and the
// E2E suite.

type fakeRepo struct {
	rows map[uuid.UUID]*repository.Template
}

func newFakeRepo() *fakeRepo {
	return &fakeRepo{rows: map[uuid.UUID]*repository.Template{}}
}

func (f *fakeRepo) Create(_ context.Context, t *repository.Template) error {
	t.ID = uuid.New()
	f.rows[t.ID] = t
	return nil
}

func (f *fakeRepo) FindByID(_ context.Context, id uuid.UUID) (*repository.Template, error) {
	t, ok := f.rows[id]
	if !ok {
		return nil, gorm.ErrRecordNotFound
	}
	return t, nil
}

func (f *fakeRepo) Update(_ context.Context, t *repository.Template) error {
	f.rows[t.ID] = t
	return nil
}
func (f *fakeRepo) Delete(_ context.Context, t *repository.Template) error {
	delete(f.rows, t.ID)
	return nil
}
func (f *fakeRepo) BaseQuery() *gorm.DB { return nil }

type published struct {
	channel string
	data    map[string]string
}

type fakePublisher struct {
	events []published
	err    error
	ctxErr error // ctx.Err() of the last publish
}

func (f *fakePublisher) Publish(ctx context.Context, channel string, data any) error {
	f.events = append(f.events, published{channel, data.(map[string]string)})
	f.ctxErr = ctx.Err()
	return f.err
}

// The write is saved before the event is sent, so a request whose deadline has
// just passed still notifies subscribers.
func TestPublishOutlivesTheRequestDeadline(t *testing.T) {
	repo, pub := newFakeRepo(), &fakePublisher{}
	svc := New(repo, pub)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	if _, err := svc.Create(ctx, "late"); err != nil {
		t.Fatal(err)
	}
	if len(pub.events) != 1 || pub.ctxErr != nil {
		t.Errorf("events = %d, publish ctx err = %v; want 1 event sent with a live context", len(pub.events), pub.ctxErr)
	}
}

func TestCreatePublishesCreated(t *testing.T) {
	repo, pub := newFakeRepo(), &fakePublisher{}
	svc := New(repo, pub)

	created, err := svc.Create(context.Background(), "hello")
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := repo.FindByID(context.Background(), created.ID); got == nil || got.Value != "hello" {
		t.Errorf("stored template = %+v, want value hello", got)
	}
	if len(pub.events) != 1 || pub.events[0].channel != ChangesChannel ||
		pub.events[0].data["action"] != "created" || pub.events[0].data["id"] != created.ID.String() {
		t.Errorf("events = %+v, want one created event for %s", pub.events, created.ID)
	}
}

func TestUpdateMissingTemplateDoesNotPublish(t *testing.T) {
	pub := &fakePublisher{}
	svc := New(newFakeRepo(), pub)

	_, err := svc.Update(context.Background(), uuid.New(), "new value")
	if !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Errorf("err = %v, want gorm.ErrRecordNotFound (the controller answers 404)", err)
	}
	if len(pub.events) != 0 {
		t.Errorf("events = %+v, want none", pub.events)
	}
}

func TestDeletePublishesDeleted(t *testing.T) {
	repo, pub := newFakeRepo(), &fakePublisher{}
	svc := New(repo, pub)
	created, _ := svc.Create(context.Background(), "bye")

	if err := svc.Delete(context.Background(), created.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.FindByID(context.Background(), created.ID); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Errorf("template still stored after delete")
	}
	if last := pub.events[len(pub.events)-1]; last.data["action"] != "deleted" {
		t.Errorf("last event = %+v, want deleted", last)
	}
}

func TestFailedPublishDoesNotFailTheWrite(t *testing.T) {
	svc := New(newFakeRepo(), &fakePublisher{err: errors.New("centrifugo down")})

	if _, err := svc.Create(context.Background(), "still saved"); err != nil {
		t.Errorf("err = %v, want nil: the write succeeded, only the event was lost", err)
	}
}
