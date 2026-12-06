package repository

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"
)

const cursorMigration = "202612050001_catalog_cursor_indexes.sql"

const (
	cursorUniversity = "11000000-0000-4000-8000-000000000001"
	cursorProgram    = "22000000-0000-4000-8000-000000000001"
	cursorCourse     = "33000000-0000-4000-8000-000000000001"
	cursorActor      = "ffffffff-ffff-4fff-8fff-ffffffffffff"
)

type cursorFixture struct {
	pool   *pgxpool.Pool
	schema string
}

func newCursorFixture(tb testing.TB, seed bool) *cursorFixture {
	tb.Helper()
	admin := testCatalogPool(tb, "")
	schema := "cursor_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	quoted := pgx.Identifier{schema}.Sanitize()
	if _, err := admin.Exec(tb.Context(), "CREATE SCHEMA "+quoted); err != nil {
		tb.Fatal(err)
	}
	tb.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if _, err := admin.Exec(ctx, "DROP SCHEMA "+quoted+" CASCADE"); err != nil {
			tb.Error(err)
		}
	})
	config := admin.Config().Copy()
	config.MaxConns = 2
	config.ConnConfig.RuntimeParams["search_path"] = schema
	config.ConnConfig.RuntimeParams["lock_timeout"] = "5s"
	config.ConnConfig.RuntimeParams["statement_timeout"] = "60s"
	pool, err := pgxpool.NewWithConfig(tb.Context(), config)
	if err != nil {
		tb.Fatal(err)
	}
	tb.Cleanup(pool.Close)
	f := &cursorFixture{
		pool:   pool,
		schema: schema,
	}
	dir := tb.TempDir()
	destination, err := os.OpenRoot(dir)
	if err != nil {
		tb.Fatal(err)
	}
	defer func() { _ = destination.Close() }()
	files, err := os.ReadDir("../../migrations")
	if err != nil {
		tb.Fatal(err)
	}
	for _, file := range files {
		// Поздние миграции не входят в исходную схему для сравнения.
		if file.IsDir() || file.Name() >= cursorMigration || file.Name() == "202609040001_seed_catalog.sql" {
			continue
		}
		data, readErr := os.ReadFile(filepath.Join("../../migrations", file.Name()))
		if readErr != nil {
			tb.Fatal(readErr)
		}
		if writeErr := destination.WriteFile(file.Name(), data, 0600); writeErr != nil {
			tb.Fatal(writeErr)
		}
	}
	if err = f.migrate(tb.Context(), dir); err != nil {
		tb.Fatal(err)
	}
	if seed {
		data, readErr := os.ReadFile("testdata/catalog_cursors.sql")
		if readErr != nil {
			tb.Fatal(readErr)
		}
		if _, err = pool.Exec(tb.Context(), string(data)); err != nil {
			tb.Fatal(err)
		}
		for _, table := range []string{"universities", "programs", "courses", "topics"} {
			if _, err = pool.Exec(tb.Context(), "VACUUM (ANALYZE) "+pgx.Identifier{table}.Sanitize()); err != nil {
				tb.Fatal(err)
			}
		}
	}

	return f
}

func (f *cursorFixture) migrate(ctx context.Context, dir string) error {
	db := stdlib.OpenDB(*f.pool.Config().ConnConfig)
	defer func() { _ = db.Close() }()
	provider, err := goose.NewProvider(goose.DialectPostgres, db, os.DirFS(dir),
		goose.WithAllowOutofOrder(true), goose.WithExcludeVersions([]int64{202609040001}))
	if err != nil {
		return err
	}
	_, err = provider.Up(ctx)

	return err
}

func (f *cursorFixture) denseKeys(tb testing.TB) {
	tb.Helper()
	for _, query := range []string{
		"UPDATE universities SET status='draft', name='Same name'",
		"UPDATE programs SET status='draft', name='Same name'",
		"UPDATE courses SET name='Same name'",
		"UPDATE topics SET order_index=0, title='Same title'",
		"ANALYZE universities", "ANALYZE programs", "ANALYZE courses", "ANALYZE topics",
	} {
		if _, err := f.pool.Exec(tb.Context(), query); err != nil {
			tb.Fatal(err)
		}
	}
}

func (f *cursorFixture) logCursorIndexSize(tb testing.TB) {

	tb.Helper()
	var count int
	var bytes int64
	err := f.pool.QueryRow(tb.Context(), `SELECT count(*), coalesce(sum(pg_relation_size(i.indexrelid)), 0)
FROM pg_index i
JOIN pg_class c ON c.oid = i.indexrelid
JOIN pg_namespace n ON n.oid = c.relnamespace
WHERE n.nspname = $1 AND c.relname LIKE '%_cursor_idx'`, f.schema).Scan(&count, &bytes)
	if err != nil {
		tb.Fatal(err)
	}
	if count != 11 {
		tb.Fatal("missing cursor indexes", count)
	}
	tb.Logf("cursor indexes=%d bytes=%d", count, bytes)
}
