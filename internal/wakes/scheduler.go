package wakes

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"fly-auth/internal/config"
	"fly-auth/internal/console"
	"fly-auth/internal/registry"

	"github.com/coder/websocket"
)

// Clock is the scheduler's view of time, swapped for a fake in tests.
type Clock interface {
	Now() time.Time
	After(d time.Duration) <-chan time.Time
}

type realClock struct{}

func (realClock) Now() time.Time                         { return time.Now() }
func (realClock) After(d time.Duration) <-chan time.Time { return time.After(d) }

// RealClock is the wall clock.
var RealClock Clock = realClock{}

// FireFunc makes one attempt to fire a wake. It returns the HTTP status or exit
// code, or nil for a command still running when the gateway let go. An error
// is retried unless it is a Refusal.
type FireFunc func(ctx context.Context, w Wake) (*int, error)

// Refusal is a fire that retrying cannot fix, such as a creator who has lost
// the access the wake needs.
type Refusal struct{ Reason string }

func (r *Refusal) Error() string { return r.Reason }

// Dispatch fires command wakes with command and the rest with request.
func Dispatch(request, command FireFunc) FireFunc {
	return func(ctx context.Context, w Wake) (*int, error) {
		if w.Command != "" {
			return command(ctx, w)
		}
		return request(ctx, w)
	}
}

// Scheduler fires due wakes. It keeps only the earliest next_fire_at in memory
// and compares it with the clock every Recheck, rather than trusting one long
// timer across a suspended machine; the store is read at boot, on Nudge, and
// when that time arrives.
type Scheduler struct {
	store  Store
	fire   FireFunc
	clock  Clock
	logger *slog.Logger
	nudge  chan struct{}
	wg     sync.WaitGroup

	Recheck  time.Duration
	RetryFor time.Duration
}

func NewScheduler(store Store, fire FireFunc, clock Clock, logger *slog.Logger) *Scheduler {
	return &Scheduler{
		store:    store,
		fire:     fire,
		clock:    clock,
		logger:   logger,
		nudge:    make(chan struct{}, 1),
		Recheck:  30 * time.Second,
		RetryFor: 10 * time.Minute,
	}
}

// Nudge makes the scheduler reload the earliest wake. Call it after any write.
func (s *Scheduler) Nudge() {
	select {
	case s.nudge <- struct{}{}:
	default:
	}
}

// Run schedules until ctx ends, then waits for fires in flight to stop.
func (s *Scheduler) Run(ctx context.Context) {
	defer s.wg.Wait()
	next := s.load(ctx)
	for {
		wait := s.Recheck
		if next != nil {
			wait = max(0, min(wait, next.Sub(s.clock.Now())))
		}
		select {
		case <-ctx.Done():
			return
		case <-s.nudge:
			next = s.load(ctx)
			continue
		case <-s.clock.After(wait):
		}
		if now := s.clock.Now(); next != nil && !now.Before(*next) {
			s.fireDue(ctx)
			next = s.load(ctx)
			// Every wake that could be claimed has moved on, so one still due
			// failed; retry it at the recheck pace rather than in a spin.
			if next != nil && !next.After(now) {
				retry := now.Add(s.Recheck)
				next = &retry
			}
		}
	}
}

// load returns the earliest pending wake. On failure it returns a time one
// Recheck out, so the store is retried at that pace rather than in a spin.
func (s *Scheduler) load(ctx context.Context) *time.Time {
	next, err := s.store.NextDue(ctx)
	if err != nil {
		s.logger.Error("load next wake", "err", err)
		retry := s.clock.Now().Add(s.Recheck)
		return &retry
	}
	return next
}

func (s *Scheduler) fireDue(ctx context.Context) {
	now := s.clock.Now()
	due, err := s.store.Due(ctx, now)
	if err != nil {
		s.logger.Error("load due wakes", "err", err)
		return
	}
	for _, w := range due {
		next, err := NextFire(&w, now)
		if err != nil {
			s.logger.Error("wake schedule unparseable", "wake", w.ID, "err", err)
			continue
		}
		claimed, err := s.store.Claim(ctx, w.ID, *w.NextFireAt, next, now)
		if err != nil {
			s.logger.Error("claim wake", "wake", w.ID, "err", err)
			continue
		}
		if claimed {
			s.wg.Add(1)
			go s.deliver(ctx, w)
		}
	}
}

// deliver fires one wake, retrying network errors with backoff for up to
// RetryFor, and records the outcome.
func (s *Scheduler) deliver(ctx context.Context, w Wake) {
	defer s.wg.Done()
	start, backoff := s.clock.Now(), 5*time.Second
	for {
		status, err := s.fire(ctx, w)
		if err == nil {
			s.logger.Info("wake fired", "wake", w.ID, "sprite", w.Sprite, "status", statusText(status))
			s.record(ctx, w.ID, status, "")
			return
		}
		if ctx.Err() != nil {
			s.interrupted(w)
			return
		}
		var refusal *Refusal
		if errors.As(err, &refusal) || s.clock.Now().Sub(start)+backoff > s.RetryFor {
			s.logger.Warn("wake failed", "wake", w.ID, "sprite", w.Sprite, "err", err)
			s.record(ctx, w.ID, nil, err.Error())
			return
		}
		select {
		case <-ctx.Done():
			s.interrupted(w)
			return
		case <-s.clock.After(backoff):
		}
		backoff = min(2*backoff, 2*time.Minute)
	}
}

// interrupted records a fire cut short by shutdown, which is already claimed
// and so will not be retried, so it shows rather than vanishing.
func (s *Scheduler) interrupted(w Wake) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	s.record(ctx, w.ID, nil, "interrupted by gateway shutdown")
}

func (s *Scheduler) record(ctx context.Context, id string, status *int, errMsg string) {
	if err := s.store.Record(ctx, id, status, errMsg); err != nil {
		s.logger.Error("record wake", "wake", id, "err", err)
	}
}

// HTTPFire sends GET <upstream><path> with the Sprites token, the same request
// the proxy would make. The upstream is looked up per fire, and the token only
// goes to a registry-valid HTTPS *.sprites.app URL.
func HTTPFire(token string, registry registry.Store) FireFunc {
	client := &http.Client{
		Timeout: 30 * time.Second,
		// Any response proves the sprite woke; following a redirect could only
		// carry the request somewhere else.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	return func(ctx context.Context, w Wake) (*int, error) {
		target, err := upstream(ctx, registry, w.Sprite)
		if err != nil {
			return nil, err
		}
		ref, err := url.Parse(w.Path)
		if err != nil {
			return nil, err
		}
		target.Path = strings.TrimRight(target.Path, "/") + ref.Path
		target.RawQuery = ref.RawQuery
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, target.String(), nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("User-Agent", "fly-auth-wakes")
		req.Header.Set("X-Gateway-Wake", w.ID)
		resp, err := client.Do(req)
		if err != nil {
			return nil, err
		}
		defer resp.Body.Close()
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<16))
		return &resp.StatusCode, nil
	}
}

// statusText renders a fire's status for logging: the HTTP status or exit
// code, or "running" for a command the gateway let go of before it exited.
func statusText(status *int) string {
	if status == nil {
		return "running"
	}
	return strconv.Itoa(*status)
}

// commandWait is how long a command wake waits for its command to exit before
// leaving it running in its session.
const commandWait = 30 * time.Second

// CommandFire runs a command wake as `shell -lc <command>` in a new TTY session
// through the Sprites API, which outlives the gateway's connection. The
// creator must still hold console access, so revoking it stops their command
// wakes too; admins is the admin allowlist, which always does.
func CommandFire(client console.Client, sprites registry.Store, orgID, shell string, admins map[string]struct{}) FireFunc {
	return func(ctx context.Context, w Wake) (*int, error) {
		entry, err := sprites.Get(ctx, w.Sprite)
		if err != nil {
			return nil, err
		}
		if _, admin := admins[strings.ToLower(w.CreatedBy)]; !admin && !(entry.Allows(w.CreatedBy) && entry.AllowsConsole(w.CreatedBy)) {
			return nil, &Refusal{Reason: w.CreatedBy + " no longer has console access"}
		}
		name := entry.Name
		if apiName, ok := console.SpriteName(entry.UpstreamURL, orgID); ok {
			name = apiName
		}
		conn, err := client.Dial(ctx, name, console.DialOptions{
			Cmd:  []string{shell, "-lc", w.Command},
			Rows: 24,
			Cols: 80,
			Env:  []string{"GATEWAY_WAKE=" + w.ID},
		})
		if err != nil {
			return nil, err
		}
		defer conn.Close(websocket.StatusNormalClosure, "wake started")
		waitCtx, cancel := context.WithTimeout(ctx, commandWait)
		defer cancel()
		code, err := conn.WaitExit(waitCtx)
		if err != nil {
			// Still running, or the connection dropped: either way the
			// session is the sprite's now.
			return nil, nil
		}
		return &code, nil
	}
}

func upstream(ctx context.Context, store registry.Store, sprite string) (*url.URL, error) {
	entry, err := store.Get(ctx, sprite)
	if errors.Is(err, registry.ErrNotFound) {
		return nil, &Refusal{Reason: "sprite is no longer registered"}
	}
	if err != nil {
		return nil, err
	}
	if err := registry.ValidateUpstream(entry.UpstreamURL, config.IsSpriteUpstream); err != nil {
		return nil, &Refusal{Reason: err.Error()}
	}
	return url.Parse(entry.UpstreamURL)
}
