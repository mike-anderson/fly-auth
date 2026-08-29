package console

import (
	"context"
	"errors"
	"sort"
	"sync"
	"time"
)

// FakeClient is an in-memory Client for the preview server. It lists and
// kills seeded sessions so the console page can be designed and
// screenshotted; Dial always fails, because there is no sprite to talk to.
//
// It lives in the non-test build on purpose: cmd/preview imports it.
type FakeClient struct {
	mu       sync.Mutex
	sessions map[string][]Session
}

var _ Client = (*FakeClient)(nil)

// ErrPreview is what FakeClient.Dial returns.
var ErrPreview = errors.New("terminal sessions are not available in preview")

// NewFakeClient seeds every sprite with two plausible sessions.
func NewFakeClient() *FakeClient {
	return &FakeClient{sessions: map[string][]Session{}}
}

func (f *FakeClient) seed(sprite string) []Session {
	now := time.Now()
	return []Session{
		{
			ID:             "180",
			Command:        "bash",
			Workdir:        "/home/sprite",
			Created:        now.Add(-42 * time.Minute),
			LastActivity:   now.Add(-3 * time.Minute),
			TTY:            true,
			Active:         true,
			BytesPerSecond: 12.5,
		},
		{
			ID:             "186",
			Command:        "bash -lc 'tail -f /var/log/app.log'",
			Workdir:        "/srv/" + sprite,
			Created:        now.Add(-4 * time.Hour),
			LastActivity:   now.Add(-90 * time.Second),
			TTY:            true,
			Active:         false,
			BytesPerSecond: 0,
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

func (f *FakeClient) Kill(_ context.Context, sprite, id, _ string, _ time.Duration) error {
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
