package apikey

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// The app_name foreign key means deleting an app in the dashboard drops its
// keys too. There is deliberately no last_used_at column: maintaining it would
// cost a write per proxied request and defeat the cache.
const schema = `
CREATE TABLE IF NOT EXISTS api_keys (
  id         text PRIMARY KEY,
  app_name   text NOT NULL REFERENCES apps(name) ON DELETE CASCADE,
  user_email text NOT NULL,
  user_id    text NOT NULL,
  user_name  text NOT NULL DEFAULT '',
  label      text NOT NULL DEFAULT '',
  token_hash bytea NOT NULL,
  created_at timestamptz NOT NULL DEFAULT now(),
  expires_at timestamptz
);
CREATE INDEX IF NOT EXISTS api_keys_user_email_idx ON api_keys (user_email)`

const columns = `id, app_name, user_email, user_id, user_name, label, token_hash, created_at, expires_at`

// PGStore is a Postgres-backed key Store.
type PGStore struct {
	pool *pgxpool.Pool
}

func NewPGStore(ctx context.Context, pool *pgxpool.Pool) (*PGStore, error) {
	if _, err := pool.Exec(ctx, schema); err != nil {
		return nil, fmt.Errorf("ensure api key schema: %w", err)
	}
	return &PGStore{pool: pool}, nil
}

func scanKey(row pgx.Row) (*Key, error) {
	var key Key
	err := row.Scan(&key.ID, &key.AppName, &key.UserEmail, &key.UserID,
		&key.UserName, &key.Label, &key.TokenHash, &key.CreatedAt, &key.ExpiresAt)
	if err != nil {
		return nil, err
	}
	return &key, nil
}

func (s *PGStore) Get(ctx context.Context, id string) (*Key, error) {
	key, err := scanKey(s.pool.QueryRow(ctx,
		`SELECT `+columns+` FROM api_keys WHERE id = $1`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("get api key %q: %w", id, err)
	}
	return key, nil
}

func (s *PGStore) ListForUser(ctx context.Context, userEmail string) ([]Key, error) {
	rows, err := s.pool.Query(ctx,
		`SELECT `+columns+` FROM api_keys WHERE user_email = $1 ORDER BY app_name, created_at`,
		userEmail)
	if err != nil {
		return nil, fmt.Errorf("list api keys: %w", err)
	}
	defer rows.Close()

	keys := []Key{}
	for rows.Next() {
		key, err := scanKey(rows)
		if err != nil {
			return nil, fmt.Errorf("scan api key: %w", err)
		}
		keys = append(keys, *key)
	}
	return keys, rows.Err()
}

func (s *PGStore) Create(ctx context.Context, key *Key) error {
	_, err := s.pool.Exec(ctx, `
INSERT INTO api_keys (id, app_name, user_email, user_id, user_name, label, token_hash, expires_at)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`,
		key.ID, key.AppName, key.UserEmail, key.UserID,
		key.UserName, key.Label, key.TokenHash, key.ExpiresAt,
	)
	if err != nil {
		return fmt.Errorf("create api key %q: %w", key.ID, err)
	}
	return nil
}

func (s *PGStore) Delete(ctx context.Context, id string) error {
	tag, err := s.pool.Exec(ctx, `DELETE FROM api_keys WHERE id = $1`, id)
	if err != nil {
		return fmt.Errorf("delete api key %q: %w", id, err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}
