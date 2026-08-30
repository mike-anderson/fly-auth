package registry

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// The table is still named apps: a Sprite here is what the UI and routes call
// a sprite, but renaming the table would need a migration this repo has no
// tooling for, so the storage name stays as it was.
const schema = `
CREATE TABLE IF NOT EXISTS apps (
  name           text PRIMARY KEY,
  upstream_url   text NOT NULL,
  allowed_emails text[] NOT NULL DEFAULT '{}',
  console_emails text[] NOT NULL DEFAULT '{}',
  files_emails   text[] NOT NULL DEFAULT '{}',
  created_at     timestamptz NOT NULL DEFAULT now(),
  updated_at     timestamptz NOT NULL DEFAULT now()
)`

// consoleColumn is applied at startup alongside schema: there is no migration
// tool, so columns added after the first release arrive additively.
const consoleColumn = `
ALTER TABLE apps ADD COLUMN IF NOT EXISTS console_emails text[] NOT NULL DEFAULT '{}'`

// filesColumn is applied at startup for the same reason as consoleColumn.
const filesColumn = `
ALTER TABLE apps ADD COLUMN IF NOT EXISTS files_emails text[] NOT NULL DEFAULT '{}'`

// PGStore is a Postgres-backed registry Store.
type PGStore struct {
	pool *pgxpool.Pool
}

// NewPGStore takes an already-connected pool so the gateway shares one pool
// across every store rather than opening a second one against Neon.
func NewPGStore(ctx context.Context, pool *pgxpool.Pool) (*PGStore, error) {
	if _, err := pool.Exec(ctx, schema); err != nil {
		return nil, fmt.Errorf("ensure registry schema: %w", err)
	}
	if _, err := pool.Exec(ctx, consoleColumn); err != nil {
		return nil, fmt.Errorf("ensure console_emails column: %w", err)
	}
	if _, err := pool.Exec(ctx, filesColumn); err != nil {
		return nil, fmt.Errorf("ensure files_emails column: %w", err)
	}
	return &PGStore{pool: pool}, nil
}

func (s *PGStore) Get(ctx context.Context, name string) (*Sprite, error) {
	var sprite Sprite
	err := s.pool.QueryRow(ctx,
		`SELECT name, upstream_url, allowed_emails, console_emails, files_emails, created_at, updated_at FROM apps WHERE name = $1`,
		name,
	).Scan(&sprite.Name, &sprite.UpstreamURL, &sprite.AllowedEmails, &sprite.ConsoleEmails, &sprite.FilesEmails, &sprite.CreatedAt, &sprite.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("get sprite %q: %w", name, err)
	}
	return &sprite, nil
}

func (s *PGStore) List(ctx context.Context) ([]Sprite, error) {
	rows, err := s.pool.Query(ctx,
		`SELECT name, upstream_url, allowed_emails, console_emails, files_emails, created_at, updated_at FROM apps ORDER BY name`)
	if err != nil {
		return nil, fmt.Errorf("list sprites: %w", err)
	}
	defer rows.Close()

	sprites := []Sprite{}
	for rows.Next() {
		var sprite Sprite
		if err := rows.Scan(&sprite.Name, &sprite.UpstreamURL, &sprite.AllowedEmails, &sprite.ConsoleEmails, &sprite.FilesEmails, &sprite.CreatedAt, &sprite.UpdatedAt); err != nil {
			return nil, fmt.Errorf("scan sprite: %w", err)
		}
		sprites = append(sprites, sprite)
	}
	return sprites, rows.Err()
}

func (s *PGStore) Upsert(ctx context.Context, sprite *Sprite) error {
	// The columns are NOT NULL, and a nil slice encodes as SQL NULL.
	consoleEmails := sprite.ConsoleEmails
	if consoleEmails == nil {
		consoleEmails = []string{}
	}
	filesEmails := sprite.FilesEmails
	if filesEmails == nil {
		filesEmails = []string{}
	}
	allowedEmails := sprite.AllowedEmails
	if allowedEmails == nil {
		allowedEmails = []string{}
	}
	_, err := s.pool.Exec(ctx, `
INSERT INTO apps (name, upstream_url, allowed_emails, console_emails, files_emails)
VALUES ($1, $2, $3, $4, $5)
ON CONFLICT (name) DO UPDATE
SET upstream_url = EXCLUDED.upstream_url,
    allowed_emails = EXCLUDED.allowed_emails,
    console_emails = EXCLUDED.console_emails,
    files_emails = EXCLUDED.files_emails,
    updated_at = now()`,
		sprite.Name, sprite.UpstreamURL, allowedEmails, consoleEmails, filesEmails,
	)
	if err != nil {
		return fmt.Errorf("upsert sprite %q: %w", sprite.Name, err)
	}
	return nil
}

func (s *PGStore) Delete(ctx context.Context, name string) error {
	tag, err := s.pool.Exec(ctx, `DELETE FROM apps WHERE name = $1`, name)
	if err != nil {
		return fmt.Errorf("delete sprite %q: %w", name, err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}
