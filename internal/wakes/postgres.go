package wakes

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// next_fire_at is NULL once a one-shot has fired; the index keeps the
// scheduler's min and due queries off a scan either way.
const schema = `
CREATE TABLE IF NOT EXISTS wakes (
  id            uuid PRIMARY KEY,
  sprite        text NOT NULL REFERENCES apps(name) ON DELETE CASCADE,
  at            timestamptz,
  cron          text,
  path          text NOT NULL DEFAULT '/',
  label         text NOT NULL DEFAULT '',
  created_by    text NOT NULL DEFAULT '',
  next_fire_at  timestamptz,
  last_fired_at timestamptz,
  last_status   int,
  last_error    text NOT NULL DEFAULT '',
  created_at    timestamptz NOT NULL DEFAULT now(),
  CHECK ((at IS NULL) <> (cron IS NULL))
);
CREATE INDEX IF NOT EXISTS wakes_next_fire_at_idx ON wakes (next_fire_at);
ALTER TABLE wakes ADD COLUMN IF NOT EXISTS command text NOT NULL DEFAULT ''`

const columns = `id, sprite, at, coalesce(cron, ''), path, command, label, created_by, next_fire_at, last_fired_at, last_status, last_error, created_at`

// PGStore is a Postgres-backed wake Store. It needs the registry's apps table.
type PGStore struct {
	pool *pgxpool.Pool
}

var _ Store = (*PGStore)(nil)

func NewPGStore(ctx context.Context, pool *pgxpool.Pool) (*PGStore, error) {
	if _, err := pool.Exec(ctx, schema); err != nil {
		return nil, fmt.Errorf("ensure wakes schema: %w", err)
	}
	return &PGStore{pool: pool}, nil
}

func (s *PGStore) query(ctx context.Context, sql string, args ...any) ([]Wake, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+columns+` FROM wakes `+sql, args...)
	if err != nil {
		return nil, fmt.Errorf("query wakes: %w", err)
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (Wake, error) {
		var w Wake
		err := row.Scan(&w.ID, &w.Sprite, &w.At, &w.Cron, &w.Path, &w.Command, &w.Label, &w.CreatedBy,
			&w.NextFireAt, &w.LastFiredAt, &w.LastStatus, &w.LastError, &w.CreatedAt)
		return w, err
	})
}

func (s *PGStore) List(ctx context.Context, sprite string) ([]Wake, error) {
	return s.query(ctx, `WHERE sprite = $1 ORDER BY next_fire_at IS NULL, next_fire_at, last_fired_at DESC`, sprite)
}

func (s *PGStore) Create(ctx context.Context, w *Wake) error {
	var cron *string
	if w.Cron != "" {
		cron = &w.Cron
	}
	tag, err := s.pool.Exec(ctx, `
WITH pruned AS (
  DELETE FROM wakes WHERE sprite = $2 AND next_fire_at IS NULL AND last_fired_at < $10
)
INSERT INTO wakes (id, sprite, at, cron, path, label, created_by, next_fire_at, created_at, command)
SELECT $1, $2, $3, $4, $5, $6, $7, $8, $9, $12
WHERE (SELECT count(*) FROM wakes WHERE sprite = $2 AND next_fire_at IS NOT NULL) < $11`,
		w.ID, w.Sprite, w.At, cron, w.Path, w.Label, w.CreatedBy, w.NextFireAt, w.CreatedAt,
		w.CreatedAt.Add(-DoneRetention), MaxPerSprite, w.Command)
	if err != nil {
		return fmt.Errorf("create wake: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrLimit
	}
	return nil
}

// Delete compares the id as text, so a malformed id is simply not found.
func (s *PGStore) Delete(ctx context.Context, sprite, id string) error {
	tag, err := s.pool.Exec(ctx, `DELETE FROM wakes WHERE sprite = $1 AND id::text = $2`, sprite, id)
	if err != nil {
		return fmt.Errorf("delete wake: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *PGStore) NextDue(ctx context.Context) (*time.Time, error) {
	var next *time.Time
	if err := s.pool.QueryRow(ctx, `SELECT min(next_fire_at) FROM wakes`).Scan(&next); err != nil {
		return nil, fmt.Errorf("next wake: %w", err)
	}
	return next, nil
}

func (s *PGStore) Due(ctx context.Context, now time.Time) ([]Wake, error) {
	return s.query(ctx, `WHERE next_fire_at <= $1 ORDER BY next_fire_at`, now)
}

func (s *PGStore) Claim(ctx context.Context, id string, expected time.Time, next *time.Time, firedAt time.Time) (bool, error) {
	tag, err := s.pool.Exec(ctx,
		`UPDATE wakes SET next_fire_at = $3, last_fired_at = $4 WHERE id = $1 AND next_fire_at = $2`,
		id, expected, next, firedAt)
	if err != nil {
		return false, fmt.Errorf("claim wake: %w", err)
	}
	return tag.RowsAffected() == 1, nil
}

func (s *PGStore) Record(ctx context.Context, id string, status *int, errMsg string) error {
	if _, err := s.pool.Exec(ctx,
		`UPDATE wakes SET last_status = $2, last_error = $3 WHERE id = $1`, id, status, errMsg); err != nil {
		return fmt.Errorf("record wake: %w", err)
	}
	return nil
}
