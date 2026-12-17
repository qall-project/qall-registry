package datastore

import (
	"context"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"sort"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/qall-project/qall-registry/server/pkg/object"
)

//go:embed migrations/*.sql
var migrationsFS embed.FS

type PostgresConfig struct {
	DSN             string
	MaxConns        int32
	MinConns        int32
	MaxConnLifetime time.Duration
}

type PostgresDataStore struct {
	pool *pgxpool.Pool
}

func NewPostgresDataStore(ctx context.Context, cfg PostgresConfig) (*PostgresDataStore, error) {
	if cfg.DSN == "" {
		return nil, fmt.Errorf("postgres datastore: DSN is required")
	}

	poolCfg, err := pgxpool.ParseConfig(cfg.DSN)
	if err != nil {
		return nil, fmt.Errorf("postgres datastore: parse DSN: %w", err)
	}

	if cfg.MaxConns > 0 {
		poolCfg.MaxConns = cfg.MaxConns
	}

	if cfg.MinConns > 0 {
		poolCfg.MinConns = cfg.MinConns
	}

	if cfg.MaxConnLifetime > 0 {
		poolCfg.MaxConnLifetime = cfg.MaxConnLifetime
	}

	pool, err := pgxpool.NewWithConfig(ctx, poolCfg)

	if err != nil {
		return nil, fmt.Errorf("postgres datastore: create pool: %w", err)
	}

	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("postgres datastore: ping: %w", err)
	}

	return &PostgresDataStore{pool: pool}, nil
}

func NewPostgresDataStoreFromPool(pool *pgxpool.Pool) (*PostgresDataStore, error) {
	if pool == nil {
		return nil, fmt.Errorf("postgres datastore: pool cannot be nil")
	}

	return &PostgresDataStore{pool: pool}, nil
}

// Close releases all pooled database connections.
func (p *PostgresDataStore) Close() error {
	if p.pool != nil {
		p.pool.Close()
	}

	return nil
}

func (p *PostgresDataStore) PutTag(ctx context.Context, tag object.Tag) error {
	if tag.Name == "" || tag.Version == "" || tag.RootHash == "" {
		return fmt.Errorf("put tag: name, version, and root_hash are required")
	}

	const query = `
		INSERT INTO tags (name, version, root_hash, updated_at)
		VALUES ($1, $2, $3, NOW())
		ON CONFLICT (name, version)
		DO UPDATE SET
			root_hash  = EXCLUDED.root_hash,
			updated_at = NOW()
	`
	if _, err := p.pool.Exec(ctx, query, tag.Name, tag.Version, tag.RootHash); err != nil {
		return fmt.Errorf("put tag (%s:%s): %w", tag.Name, tag.Version, err)
	}
	return nil
}

func (p *PostgresDataStore) PutTags(ctx context.Context, tags []object.Tag) error {
	if len(tags) == 0 {
		return nil
	}

	for i, t := range tags {
		if t.Name == "" || t.Version == "" || t.RootHash == "" {
			return fmt.Errorf("put tags[%d]: name, version, and root_hash are required", i)
		}
	}

	tx, err := p.pool.Begin(ctx)

	if err != nil {
		return fmt.Errorf("put tags: begin tx: %w", err)
	}

	defer tx.Rollback(ctx)

	const query = `
		INSERT INTO tags (name, version, root_hash, updated_at)
		VALUES ($1, $2, $3, NOW())
		ON CONFLICT (name, version)
		DO UPDATE SET
			root_hash  = EXCLUDED.root_hash,
			updated_at = NOW()
	`

	batch := &pgx.Batch{}
	for _, t := range tags {
		batch.Queue(query, t.Name, t.Version, t.RootHash)
	}

	br := tx.SendBatch(ctx, batch)
	for i := range tags {
		if _, err := br.Exec(); err != nil {
			_ = br.Close()
			return fmt.Errorf("put tags[%d] (%s:%s): %w", i, tags[i].Name, tags[i].Version, err)
		}
	}

	if err := br.Close(); err != nil {
		return fmt.Errorf("put tags: close batch: %w", err)
	}

	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("put tags: commit tx: %w", err)
	}

	return nil
}

// ResolveTag looks up the root_hash for a given (name, version).
// Returns ("", false, nil) when no matching tag exists.
func (p *PostgresDataStore) ResolveTag(ctx context.Context, name, version string) (string, bool, error) {
	if name == "" || version == "" {
		return "", false, fmt.Errorf("resolve tag: name and version are required")
	}

	const query = `
		SELECT root_hash
		FROM tags
		WHERE name = $1 AND version = $2
	`
	var rootHash string
	err := p.pool.QueryRow(ctx, query, name, version).Scan(&rootHash)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return "", false, nil
		}
		return "", false, fmt.Errorf("resolve tag (%s:%s): %w", name, version, err)
	}

	return rootHash, true, nil
}

// ListTags returns all tags matching the given name ordered by version ascending.
func (p *PostgresDataStore) ListTags(ctx context.Context, name string) ([]object.Tag, error) {
	if name == "" {
		return nil, fmt.Errorf("list tags: name is required")
	}

	const query = `
		SELECT name, version, root_hash
		FROM tags
		WHERE name = $1
		ORDER BY version ASC
	`
	rows, err := p.pool.Query(ctx, query, name)
	if err != nil {
		return nil, fmt.Errorf("list tags (%s): %w", name, err)
	}
	defer rows.Close()

	var tags []object.Tag
	for rows.Next() {
		var t object.Tag
		if err := rows.Scan(&t.Name, &t.Version, &t.RootHash); err != nil {
			return nil, fmt.Errorf("list tags (%s): scan row: %w", name, err)
		}
		tags = append(tags, t)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list tags (%s): iterate rows: %w", name, err)
	}

	return tags, nil
}

// DeleteTag removes a tag identified by (name, version).
// Returns true if a row was deleted, or false if the tag did not exist.
func (p *PostgresDataStore) DeleteTag(ctx context.Context, name, version string) (bool, error) {
	if name == "" || version == "" {
		return false, fmt.Errorf("delete tag: name and version are required")
	}

	const query = `
		DELETE FROM tags
		WHERE name = $1 AND version = $2
	`
	cmdTag, err := p.pool.Exec(ctx, query, name, version)
	if err != nil {
		return false, fmt.Errorf("delete tag (%s:%s): %w", name, version, err)
	}

	return cmdTag.RowsAffected() > 0, nil
}

func (r *PostgresDataStore) Migrate(ctx context.Context) error {
	const createTrackingTable = `
		CREATE TABLE IF NOT EXISTS schema_migrations (
			version    TEXT PRIMARY KEY,
			applied_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
		);`

	if _, err := r.pool.Exec(ctx, createTrackingTable); err != nil {
		return fmt.Errorf("create schema_migrations table: %w", err)
	}

	entries, err := fs.ReadDir(migrationsFS, "migrations")
	if err != nil {
		return fmt.Errorf("read embedded migrations: %w", err)
	}

	sort.Slice(entries, func(i, j int) bool {
		return entries[i].Name() < entries[j].Name()
	})

	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		version := entry.Name()

		var applied bool
		err := r.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version = $1)`, version).Scan(&applied)
		if err != nil {
			return fmt.Errorf("check migration %s: %w", version, err)
		}
		if applied {
			continue
		}

		sqlBytes, err := migrationsFS.ReadFile("migrations/" + version)
		if err != nil {
			return fmt.Errorf("read migration %s: %w", version, err)
		}

		tx, err := r.pool.Begin(ctx)
		if err != nil {
			return fmt.Errorf("begin tx for migration %s: %w", version, err)
		}

		if _, err := tx.Exec(ctx, string(sqlBytes)); err != nil {
			_ = tx.Rollback(ctx)
			return fmt.Errorf("exec migration %s: %w", version, err)
		}

		if _, err := tx.Exec(ctx, `INSERT INTO schema_migrations (version) VALUES ($1)`, version); err != nil {
			_ = tx.Rollback(ctx)
			return fmt.Errorf("record migration %s: %w", version, err)
		}

		if err := tx.Commit(ctx); err != nil {
			return fmt.Errorf("commit migration %s: %w", version, err)
		}
	}

	return nil
}
