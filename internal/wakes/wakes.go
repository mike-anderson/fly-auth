// Package wakes wakes a registered sprite at a set time, one-shot ("at T") or
// recurring ("cron expr"), by sending a GET to its upstream URL or by running
// a command on it. The gateway is always on, so it is the clock a paused
// sprite cannot be.
package wakes

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/robfig/cron/v3"
)

const (
	// MaxPerSprite caps the pending wakes one sprite may hold.
	MaxPerSprite = 50
	// MaxAhead is how far in the future a one-shot may be booked.
	MaxAhead = 30 * 24 * time.Hour
	// MinInterval is the shortest gap a cron schedule may have between fires.
	MinInterval = 5 * time.Minute
	// DoneRetention is how long a fired one-shot stays listed with its result.
	DoneRetention = 7 * 24 * time.Hour
)

// Wake is one booked wake. Exactly one of At and Cron is set.
type Wake struct {
	ID     string     `json:"id"`
	Sprite string     `json:"sprite"`
	At     *time.Time `json:"at,omitempty"`
	Cron   string     `json:"cron,omitempty"`
	// Path is requested on the sprite's upstream URL; it always starts with a
	// single "/" and may carry a query. It is empty for a command wake.
	Path string `json:"path,omitempty"`
	// Command, when set, is run on the sprite through a login shell instead
	// of sending a request.
	Command   string `json:"command,omitempty"`
	Label     string `json:"label"`
	CreatedBy string `json:"created_by"`
	// NextFireAt is nil once a one-shot has fired: the row stays, marked done,
	// so its result can be shown until DoneRetention passes.
	NextFireAt  *time.Time `json:"next_fire_at"`
	LastFiredAt *time.Time `json:"last_fired_at,omitempty"`
	// LastStatus is the HTTP status or command exit code of the last fire. It
	// is nil with LastError set when the fire failed, and nil without it when
	// the command was still running as the gateway let go.
	LastStatus *int      `json:"last_status,omitempty"`
	LastError  string    `json:"last_error,omitempty"`
	CreatedAt  time.Time `json:"created_at"`
}

// Done reports whether the wake is a one-shot that has already fired.
func (w *Wake) Done() bool { return w.NextFireAt == nil }

// Failed reports whether the last fire went wrong: no response, or a command
// that exited non-zero.
func (w *Wake) Failed() bool {
	return w.LastError != "" || (w.Command != "" && w.LastStatus != nil && *w.LastStatus != 0)
}

// Outcome describes the last fire for display, or "" before the first.
func (w *Wake) Outcome() string {
	switch {
	case w.LastError != "":
		return "failed"
	case w.LastStatus != nil && w.Command != "":
		return fmt.Sprintf("exit %d", *w.LastStatus)
	case w.LastStatus != nil:
		return fmt.Sprint(*w.LastStatus)
	case w.LastFiredAt != nil && w.Command != "":
		return "running"
	}
	return ""
}

// Request is what a caller books: {"at": RFC3339} or {"cron": "m h dom mon dow"},
// plus an optional path or command, and a label.
type Request struct {
	At      *time.Time `json:"at,omitempty"`
	Cron    string     `json:"cron,omitempty"`
	Path    string     `json:"path,omitempty"`
	Command string     `json:"command,omitempty"`
	Label   string     `json:"label,omitempty"`
}

// ValidationError is a rejected Request. Its message is safe to show the
// caller verbatim.
type ValidationError struct{ Message string }

func (e *ValidationError) Error() string { return e.Message }

var (
	ErrNotFound = errors.New("wake not found")
	// ErrLimit is returned by Create when the sprite already holds
	// MaxPerSprite pending wakes.
	ErrLimit = errors.New("too many wakes for this sprite")
)

// Store persists wakes. The scheduler reads it only at boot, after a nudge,
// and when a wake is due, so the database is free to scale to zero between.
type Store interface {
	// List returns one sprite's wakes: pending ones by next fire, then done
	// one-shots, newest first.
	List(ctx context.Context, sprite string) ([]Wake, error)
	// Create inserts a wake, failing with ErrLimit at MaxPerSprite pending
	// wakes. It also prunes the sprite's done one-shots older than
	// DoneRetention.
	Create(ctx context.Context, w *Wake) error
	// Delete removes one of sprite's wakes; another sprite's id is ErrNotFound.
	Delete(ctx context.Context, sprite, id string) error
	// NextDue returns the earliest pending next_fire_at, or nil when nothing
	// is pending.
	NextDue(ctx context.Context) (*time.Time, error)
	// Due returns every pending wake whose next_fire_at is at or before now.
	Due(ctx context.Context, now time.Time) ([]Wake, error)
	// Claim atomically moves a wake from expected to next (nil marks a
	// one-shot done) and stamps last_fired_at. It reports false when another
	// claimer got there first, which is what makes a second machine harmless.
	Claim(ctx context.Context, id string, expected time.Time, next *time.Time, firedAt time.Time) (bool, error)
	// Record stores the outcome of a fire. A wake deleted meanwhile is not an
	// error.
	Record(ctx context.Context, id string, status *int, errMsg string) error
}

// New validates req and returns the wake to store for sprite, due first at
// its next fire after now.
func New(sprite, createdBy string, req Request, now time.Time) (*Wake, error) {
	w := &Wake{
		ID:        newID(),
		Sprite:    sprite,
		Cron:      strings.TrimSpace(req.Cron),
		Path:      req.Path,
		Command:   strings.TrimSpace(req.Command),
		Label:     strings.TrimSpace(req.Label),
		CreatedBy: createdBy,
		CreatedAt: now,
	}
	if w.Command == "" && w.Path == "" {
		w.Path = "/"
	}
	switch {
	case w.Command != "" && w.Path != "":
		return nil, invalid("set either path or command, not both")
	case w.Command != "":
		if len(w.Command) > 4096 || strings.ContainsRune(w.Command, 0) {
			return nil, invalid("command must be at most 4096 characters")
		}
	default:
		if err := validatePath(w.Path); err != nil {
			return nil, err
		}
	}
	if len(w.Label) > 100 {
		return nil, invalid("label must be at most 100 characters")
	}
	switch {
	case req.At != nil && w.Cron != "":
		return nil, invalid("set either at or cron, not both")
	case req.At != nil:
		at := req.At.UTC()
		if !at.After(now) {
			return nil, invalid("at must be in the future")
		}
		if at.After(now.Add(MaxAhead)) {
			return nil, invalid("at must be within 30 days")
		}
		w.At, w.NextFireAt = &at, &at
	case w.Cron != "":
		schedule, err := cron.ParseStandard(w.Cron)
		if err != nil {
			return nil, invalid("cron must be a 5-field expression: " + err.Error())
		}
		next := schedule.Next(now)
		if next.IsZero() {
			return nil, invalid("cron never fires")
		}
		if tooFrequent(schedule, now) {
			return nil, invalid("cron must not fire more than once every 5 minutes")
		}
		w.NextFireAt = &next
	default:
		return nil, invalid("set at (RFC3339) or cron")
	}
	return w, nil
}

// NextFire is when a wake fires after one fired at now: the cron schedule's
// next time, or nil for a one-shot, which is then done. Counting from now
// rather than from the missed time is what stops a down gateway replaying
// every run it slept through.
func NextFire(w *Wake, now time.Time) (*time.Time, error) {
	if w.Cron == "" {
		return nil, nil
	}
	schedule, err := cron.ParseStandard(w.Cron)
	if err != nil {
		return nil, err
	}
	// A schedule with no next time is done, rather than due forever.
	if next := schedule.Next(now); !next.IsZero() {
		return &next, nil
	}
	return nil, nil
}

// tooFrequent looks for a gap under MinInterval among the upcoming fires. A
// 5-field expression shows its tightest gap within a day, and 2000 fires at
// the 5-minute floor span almost a week.
func tooFrequent(schedule cron.Schedule, now time.Time) bool {
	prev := schedule.Next(now)
	for range 2000 {
		next := schedule.Next(prev)
		if next.IsZero() || next.Sub(now) > 366*24*time.Hour {
			return false
		}
		if next.Sub(prev) < MinInterval {
			return true
		}
		prev = next
	}
	return false
}

// validatePath admits only a path on the sprite's own host, so a wake can never
// be pointed somewhere the token should not go.
func validatePath(path string) error {
	u, err := url.Parse(path)
	if err != nil || !strings.HasPrefix(path, "/") || strings.HasPrefix(path, "//") ||
		strings.ContainsAny(path, "\\\x00\r\n") || u.Scheme != "" || u.Host != "" || len(path) > 1024 {
		return invalid("path must start with a single / and name no host")
	}
	return nil
}

func invalid(message string) error { return &ValidationError{Message: message} }

func newID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:])
}
