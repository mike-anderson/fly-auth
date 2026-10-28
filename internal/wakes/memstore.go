package wakes

import (
	"context"
	"sort"
	"sync"
	"time"
)

// MemStore is an in-memory Store for the preview server and tests. Unlike
// PGStore it has no foreign key, so deleting a sprite leaves its wakes.
type MemStore struct {
	mu    sync.Mutex
	wakes map[string]*Wake
}

var _ Store = (*MemStore)(nil)

func NewMemStore() *MemStore { return &MemStore{wakes: map[string]*Wake{}} }

func (m *MemStore) List(_ context.Context, sprite string) ([]Wake, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := []Wake{}
	for _, w := range m.wakes {
		if w.Sprite == sprite {
			out = append(out, *w)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		switch {
		case a.Done() != b.Done():
			return !a.Done()
		case !a.Done():
			return a.NextFireAt.Before(*b.NextFireAt)
		default:
			return a.LastFiredAt.After(*b.LastFiredAt)
		}
	})
	return out, nil
}

func (m *MemStore) Create(_ context.Context, w *Wake) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	pending := 0
	for id, other := range m.wakes {
		switch {
		case other.Sprite != w.Sprite:
		case !other.Done():
			pending++
		case other.LastFiredAt.Before(w.CreatedAt.Add(-DoneRetention)):
			delete(m.wakes, id)
		}
	}
	if pending >= MaxPerSprite {
		return ErrLimit
	}
	stored := *w
	m.wakes[w.ID] = &stored
	return nil
}

func (m *MemStore) Delete(_ context.Context, sprite, id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if w, ok := m.wakes[id]; !ok || w.Sprite != sprite {
		return ErrNotFound
	}
	delete(m.wakes, id)
	return nil
}

func (m *MemStore) NextDue(context.Context) (*time.Time, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var next *time.Time
	for _, w := range m.wakes {
		if !w.Done() && (next == nil || w.NextFireAt.Before(*next)) {
			t := *w.NextFireAt
			next = &t
		}
	}
	return next, nil
}

func (m *MemStore) Due(_ context.Context, now time.Time) ([]Wake, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := []Wake{}
	for _, w := range m.wakes {
		if !w.Done() && !w.NextFireAt.After(now) {
			out = append(out, *w)
		}
	}
	return out, nil
}

func (m *MemStore) Claim(_ context.Context, id string, expected time.Time, next *time.Time, firedAt time.Time) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	w, ok := m.wakes[id]
	if !ok || w.Done() || !w.NextFireAt.Equal(expected) {
		return false, nil
	}
	w.NextFireAt, w.LastFiredAt = next, &firedAt
	return true, nil
}

func (m *MemStore) Record(_ context.Context, id string, status *int, errMsg string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if w, ok := m.wakes[id]; ok {
		w.LastStatus, w.LastError = status, errMsg
	}
	return nil
}
