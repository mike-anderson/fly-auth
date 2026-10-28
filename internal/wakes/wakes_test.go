package wakes

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"fly-auth/internal/console"
	"fly-auth/internal/registry"
	"github.com/jackc/pgx/v5/pgxpool"
)

var t0 = time.Date(2026, 10, 27, 12, 0, 0, 0, time.UTC)

// fakeClock stands still unless advance is set, in which case every After
// jumps time forward by its duration and fires at once.
type fakeClock struct {
	mu      sync.Mutex
	now     time.Time
	advance bool
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) After(d time.Duration) <-chan time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	ch := make(chan time.Time, 1)
	if c.advance {
		c.now = c.now.Add(d)
	}
	if c.advance || d <= 0 {
		ch <- c.now
	}
	return ch
}

var quiet = slog.New(slog.NewTextHandler(io.Discard, nil))

func mustNew(t *testing.T, req Request, now time.Time) *Wake {
	t.Helper()
	w, err := New("igor", "a@example.com", req, now)
	if err != nil {
		t.Fatalf("New(%+v) error = %v", req, err)
	}
	return w
}

func counter(n *atomic.Int32) FireFunc {
	return func(context.Context, Wake) (*int, error) { n.Add(1); return new(200), nil }
}

func eventually(t *testing.T, cond func() bool) {
	t.Helper()
	for deadline := time.Now().Add(2 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		if cond() {
			return
		}
	}
	t.Fatal("condition never held")
}

func only(t *testing.T, store Store) Wake {
	t.Helper()
	list, _ := store.List(context.Background(), "igor")
	if len(list) != 1 {
		t.Fatalf("expected one wake, got %d", len(list))
	}
	return list[0]
}

func TestNewValidation(t *testing.T) {
	past, soon, far := t0.Add(-time.Minute), t0.Add(time.Hour), t0.Add(31*24*time.Hour)
	for _, req := range []Request{
		{},
		{At: &past},
		{At: &far},
		{At: &soon, Cron: "0 3 * * *"},
		{Cron: "not cron"},
		{Cron: "* * * * *"},
		{Cron: "0,1 3 * * *"},
		{Cron: "@every 1m"},
		{Cron: "0 0 30 2 *"},
		{At: &soon, Path: "relative"},
		{At: &soon, Path: "//evil.example/x"},
		{At: &soon, Path: "https://evil.example/x"},
		{At: &soon, Path: "/a\\b"},
		{At: &soon, Path: "/x", Command: "true"},
		{At: &soon, Command: strings.Repeat("x", 4097)},
	} {
		var verr *ValidationError
		if _, err := New("igor", "", req, t0); !errors.As(err, &verr) {
			t.Errorf("New(%+v) = %v, want a ValidationError", req, err)
		}
	}
	for _, req := range []Request{
		{At: &soon, Path: "/resume?job=1"},
		{Cron: "*/5 * * * *"},
		{Cron: "CRON_TZ=America/Toronto 0 3 * * *"},
		{At: &soon, Command: "cd ~/app && ./resume.sh"},
	} {
		mustNew(t, req, t0)
	}
}

func TestMemStoreLimit(t *testing.T) {
	store := NewMemStore()
	for i := range MaxPerSprite + 1 {
		err := store.Create(context.Background(), mustNew(t, Request{Cron: "0 3 * * *"}, t0))
		if (i == MaxPerSprite) != errors.Is(err, ErrLimit) {
			t.Fatalf("create %d: %v", i, err)
		}
	}
}

func TestOneShotFiresOnceAndIsMarkedDone(t *testing.T) {
	store := NewMemStore()
	w := mustNew(t, Request{At: new(t0.Add(time.Minute))}, t0)
	_ = store.Create(context.Background(), w)
	var fires atomic.Int32
	clock := &fakeClock{now: t0.Add(2 * time.Minute)}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { NewScheduler(store, counter(&fires), clock, quiet).Run(ctx); close(done) }()

	eventually(t, func() bool { got := only(t, store); return got.LastStatus != nil })
	cancel()
	<-done
	got := only(t, store)
	if fires.Load() != 1 || !got.Done() || *got.LastStatus != 200 {
		t.Fatalf("fires=%d done=%v status=%v", fires.Load(), got.Done(), got.LastStatus)
	}
}

func TestMissedCronFiresOnceAtBoot(t *testing.T) {
	store := NewMemStore()
	w := mustNew(t, Request{Cron: "*/5 * * * *"}, t0)
	_ = store.Create(context.Background(), w)
	var fires atomic.Int32
	// Two hours of missed five-minute runs.
	clock := &fakeClock{now: t0.Add(2 * time.Hour)}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go NewScheduler(store, counter(&fires), clock, quiet).Run(ctx)

	eventually(t, func() bool { return only(t, store).LastStatus != nil })
	time.Sleep(20 * time.Millisecond)
	if got := only(t, store); fires.Load() != 1 || !got.NextFireAt.After(clock.Now()) {
		t.Fatalf("fires=%d next=%v", fires.Load(), got.NextFireAt)
	}
}

func TestCronAdvances(t *testing.T) {
	store := NewMemStore()
	_ = store.Create(context.Background(), mustNew(t, Request{Cron: "*/5 * * * *"}, t0))
	var fires atomic.Int32
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go NewScheduler(store, counter(&fires), &fakeClock{now: t0, advance: true}, quiet).Run(ctx)

	eventually(t, func() bool { return fires.Load() >= 3 })
	if got := only(t, store); !got.NextFireAt.After(*got.LastFiredAt) {
		t.Fatalf("next %v is not after last fire %v", got.NextFireAt, got.LastFiredAt)
	}
}

func TestTwoSchedulersFireOnce(t *testing.T) {
	store := NewMemStore()
	_ = store.Create(context.Background(), mustNew(t, Request{At: new(t0.Add(time.Minute))}, t0))
	var fires atomic.Int32
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	for range 2 {
		go NewScheduler(store, counter(&fires), &fakeClock{now: t0.Add(time.Hour)}, quiet).Run(ctx)
	}
	eventually(t, func() bool { return only(t, store).LastStatus != nil })
	time.Sleep(20 * time.Millisecond)
	if fires.Load() != 1 {
		t.Fatalf("fired %d times", fires.Load())
	}
}

func TestNetworkErrorRetriesThenRecords(t *testing.T) {
	store := NewMemStore()
	w := mustNew(t, Request{At: new(t0.Add(time.Minute))}, t0)
	_ = store.Create(context.Background(), w)
	var attempts atomic.Int32
	fail := func(context.Context, Wake) (*int, error) {
		attempts.Add(1)
		return nil, errors.New("dial tcp: refused")
	}
	s := NewScheduler(store, fail, &fakeClock{now: t0, advance: true}, quiet)
	s.wg.Add(1)
	s.deliver(context.Background(), *w)

	got := only(t, store)
	if attempts.Load() < 3 || got.LastStatus != nil || got.LastError != "dial tcp: refused" {
		t.Fatalf("attempts=%d status=%v err=%q", attempts.Load(), got.LastStatus, got.LastError)
	}
}

func TestRefusalIsNotRetried(t *testing.T) {
	store := NewMemStore()
	w := mustNew(t, Request{At: new(t0.Add(time.Minute)), Command: "true"}, t0)
	_ = store.Create(context.Background(), w)
	var attempts atomic.Int32
	refuse := func(context.Context, Wake) (*int, error) { attempts.Add(1); return nil, &Refusal{Reason: "no console"} }
	s := NewScheduler(store, refuse, &fakeClock{now: t0, advance: true}, quiet)
	s.wg.Add(1)
	s.deliver(context.Background(), *w)

	if got := only(t, store); attempts.Load() != 1 || got.LastError != "no console" || !got.Failed() {
		t.Fatalf("attempts=%d err=%q", attempts.Load(), got.LastError)
	}
}

// dialRecorder is a console client that records the session it was asked to
// open and refuses it.
type dialRecorder struct {
	console.Client
	sprite string
	opts   console.DialOptions
}

func (d *dialRecorder) Dial(_ context.Context, sprite string, opts console.DialOptions) (*console.Conn, error) {
	d.sprite, d.opts = sprite, opts
	return nil, errors.New("no sprite here")
}

func TestCommandFire(t *testing.T) {
	sprites := registry.NewMemStore()
	_ = sprites.Upsert(context.Background(), &registry.Sprite{
		Name:          "igor",
		UpstreamURL:   "https://igor-org.sprites.app",
		AllowedEmails: []string{"op@example.com", "viewer@example.com"},
		ConsoleEmails: []string{"op@example.com"},
	})
	client := &dialRecorder{}
	fire := CommandFire(client, sprites, "org", "bash", map[string]struct{}{"admin@example.com": {}})

	var refusal *Refusal
	if _, err := fire(context.Background(), Wake{Sprite: "igor", Command: "true", CreatedBy: "viewer@example.com"}); !errors.As(err, &refusal) || client.sprite != "" {
		t.Fatalf("creator without console = %v, dialed %q", err, client.sprite)
	}
	for _, creator := range []string{"op@example.com", "admin@example.com"} {
		if _, err := fire(context.Background(), Wake{ID: "w1", Sprite: "igor", Command: "./resume.sh", CreatedBy: creator}); err == nil || errors.As(err, &refusal) {
			t.Fatalf("%s: want the dial error, got %v", creator, err)
		}
		if client.sprite != "igor" || strings.Join(client.opts.Cmd, " ") != "bash -lc ./resume.sh" {
			t.Fatalf("%s: dialed %q with %v", creator, client.sprite, client.opts.Cmd)
		}
	}
}

func TestHTTPFireRefusesNonSpriteUpstream(t *testing.T) {
	sprites := registry.NewMemStore()
	_ = sprites.Upsert(context.Background(), &registry.Sprite{Name: "igor", UpstreamURL: "https://example.com"})
	if _, err := HTTPFire("token", sprites)(context.Background(), Wake{Sprite: "igor", Path: "/"}); err == nil {
		t.Fatal("expected a non-sprites.app upstream to be refused")
	}
}

// TestPGStore runs against a scratch database named by WAKES_TEST_DATABASE_URL.
func TestPGStore(t *testing.T) {
	dsn := os.Getenv("WAKES_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("WAKES_TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	sprites, err := registry.NewPGStore(ctx, pool)
	if err != nil {
		t.Fatal(err)
	}
	store, err := NewPGStore(ctx, pool)
	if err != nil {
		t.Fatal(err)
	}
	_ = sprites.Upsert(ctx, &registry.Sprite{Name: "igor", UpstreamURL: "https://igor-x.sprites.app", AllowedEmails: []string{"a@example.com"}})
	t.Cleanup(func() { _ = sprites.Delete(ctx, "igor") })

	w := mustNew(t, Request{Cron: "*/5 * * * *"}, time.Now())
	if err := store.Create(ctx, w); err != nil {
		t.Fatal(err)
	}
	next := w.NextFireAt.Add(5 * time.Minute)
	first, _ := store.Claim(ctx, w.ID, *w.NextFireAt, &next, time.Now())
	second, _ := store.Claim(ctx, w.ID, *w.NextFireAt, &next, time.Now())
	if !first || second {
		t.Fatalf("claims = %v, %v; want exactly the first to win", first, second)
	}
	if err := store.Delete(ctx, "other", w.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("delete from another sprite = %v", err)
	}
	if err := sprites.Delete(ctx, "igor"); err != nil {
		t.Fatal(err)
	}
	if list, _ := store.List(ctx, "igor"); len(list) != 0 {
		t.Fatalf("deleting the sprite left %d wakes", len(list))
	}
}
