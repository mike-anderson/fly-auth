package console

import (
	"context"
	"errors"
	"sort"
	"sync"
	"time"
)

// FakeClient is an in-memory Client for the preview server: it lists and kills
// seeded sessions, and Dial always fails because there is no sprite to talk
// to. It is outside a _test.go file because cmd/preview imports it.
type FakeClient struct {
	mu       sync.Mutex
	sessions map[string][]Session
}

var _ Client = (*FakeClient)(nil)

// ErrPreview is what FakeClient.Dial returns.
var ErrPreview = errors.New("terminal sessions are not available in preview")

// NewFakeClient returns an empty client; each sprite's sessions are seeded on
// first touch.
func NewFakeClient() *FakeClient {
	return &FakeClient{sessions: map[string][]Session{}}
}

func (f *FakeClient) seed(sprite string) []Session {
	now := time.Now()
	return []Session{
		{
			ID:           "180",
			Command:      "bash",
			Workdir:      "/home/sprite",
			Active:       true,
			Created:      now.Add(-42 * time.Minute),
			LastActivity: now.Add(-3 * time.Minute),
		},
		{
			ID:           "186",
			Command:      "bash -lc 'tail -f /var/log/app.log'",
			Workdir:      "/srv/" + sprite,
			Created:      now.Add(-4 * time.Hour),
			LastActivity: now.Add(-90 * time.Second),
		},
	}
}

func (f *FakeClient) ListSessions(_ context.Context, sprite string) ([]Session, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	list, ok := f.sessions[sprite]
	if !ok {
		list = f.seed(sprite)
		f.sessions[sprite] = list
	}
	out := append([]Session(nil), list...)
	sort.Slice(out, func(i, j int) bool { return out[i].Created.After(out[j].Created) })
	return out, nil
}

func (f *FakeClient) Dial(context.Context, string, DialOptions) (*Conn, error) {
	return nil, ErrPreview
}

// fakeWarmedAt is when the preview's warm sprite paused, so its arc drains
// over the preview's first minutes.
var fakeWarmedAt = time.Now().Add(-30 * time.Second)

// Statuses gives the preview's seeded sprites one of each status. Workbench
// runs for 15s of every minute and is reported cold the rest, as the real API
// does with a sprite between requests.
func (f *FakeClient) Statuses(context.Context) (map[string]SpriteStatus, error) {
	workbench := "cold"
	if time.Since(fakeWarmedAt)%time.Minute < 15*time.Second {
		workbench = "running"
	}
	return map[string]SpriteStatus{
		"sandbox":         {Status: "running"},
		"notebook-9jz2m":  {Status: "warm", LastWarmingAt: &fakeWarmedAt},
		"workbench-2plq7": {Status: workbench},
	}, nil
}

func (f *FakeClient) Kill(_ context.Context, sprite, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	list, ok := f.sessions[sprite]
	if !ok {
		list = f.seed(sprite)
	}
	kept := make([]Session, 0, len(list))
	for _, session := range list {
		if session.ID != id {
			kept = append(kept, session)
		}
	}
	f.sessions[sprite] = kept
	return nil
}
