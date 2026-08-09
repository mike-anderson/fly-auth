package registry

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const schema = `
CREATE TABLE IF NOT EXISTS apps (
  name           text PRIMARY KEY,
  upstream_url   text NOT NULL,
  allowed_emails text[] NOT NULL DEFAULT '{}',
  created_at     timestamptz NOT NULL DEFAULT now(),
  updated_at     timestamptz NOT NULL DEFAULT now()
)`

// PGStore is a Postgres-backed registry Store.
type PGStore struct {
	pool *pgxpool.Pool
}

func NewPGStore(ctx context.Context, databaseURL string) (*PGStore, error) {
	pool, err := pgxpool.New(ctx, databaseURL)
	if err != nil {
		return nil, fmt.Errorf("connect to registry database: %w", err)
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("ping registry database: %w", err)
	}
	if _, err := pool.Exec(ctx, schema); err != nil {
		pool.Close()
		return nil, fmt.Errorf("ensure registry schema: %w", err)
	}
	return &PGStore{pool: pool}, nil
}

func (s *PGStore) Get(ctx context.Context, name string) (*App, error) {
	var app App
	err := s.pool.QueryRow(ctx,
		`SELECT name, upstream_url, allowed_emails, created_at, updated_at FROM apps WHERE name = $1`,
		name,
	).Scan(&app.Name, &app.UpstreamURL, &app.AllowedEmails, &app.CreatedAt, &app.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("get app %q: %w", name, err)
	}
	return &app, nil
}

func (s *PGStore) List(ctx context.Context) ([]App, error) {
	rows, err := s.pool.Query(ctx,
		`SELECT name, upstream_url, allowed_emails, created_at, updated_at FROM apps ORDER BY name`)
	if err != nil {
		return nil, fmt.Errorf("list apps: %w", err)
	}
	defer rows.Close()

	apps := []App{}
	for rows.Next() {
		var app App
		if err := rows.Scan(&app.Name, &app.UpstreamURL, &app.AllowedEmails, &app.CreatedAt, &app.UpdatedAt); err != nil {
			return nil, fmt.Errorf("scan app: %w", err)
		}
		apps = append(apps, app)
	}
	return apps, rows.Err()
}

func (s *PGStore) Upsert(ctx context.Context, app *App) error {
	_, err := s.pool.Exec(ctx, `
INSERT INTO apps (name, upstream_url, allowed_emails)
VALUES ($1, $2, $3)
ON CONFLICT (name) DO UPDATE
SET upstream_url = EXCLUDED.upstream_url,
    allowed_emails = EXCLUDED.allowed_emails,
    updated_at = now()`,
		app.Name, app.UpstreamURL, app.AllowedEmails,
	)
	if err != nil {
		return fmt.Errorf("upsert app %q: %w", app.Name, err)
	}
	return nil
}

func (s *PGStore) Delete(ctx context.Context, name string) error {
	tag, err := s.pool.Exec(ctx, `DELETE FROM apps WHERE name = $1`, name)
	if err != nil {
		return fmt.Errorf("delete app %q: %w", name, err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *PGStore) Close() {
	s.pool.Close()
}
