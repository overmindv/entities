package repository

import (
	"context"
	"crypto/sha256"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/overmindv/entities/internal/domain"
	"github.com/pressly/goose/v3"
)

func testLogoPool(tb testing.TB) *pgxpool.Pool {
	tb.Helper()
	admin := testCatalogPool(tb, "")
	var extensionReady bool
	if err := admin.QueryRow(tb.Context(), "SELECT EXISTS(SELECT 1 FROM pg_extension WHERE extname='pgcrypto')").Scan(&extensionReady); err != nil {
		tb.Fatal(err)
	}
	// Расширение не должно стать собственностью схемы, удаляемой после теста.
	if !extensionReady {
		tb.Fatal("apply initial Entities migrations to ENTITIES_TEST_DSN before running component tests")
	}
	schema := "logo_test_" + strings.ReplaceAll(uuid.NewString(), "-", "")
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
	config.ConnConfig.RuntimeParams["search_path"] = quoted
	config.ConnConfig.RuntimeParams["lock_timeout"] = "2s"
	config.ConnConfig.RuntimeParams["statement_timeout"] = "30s"
	pool, err := pgxpool.NewWithConfig(tb.Context(), config)
	if err != nil {
		tb.Fatal(err)
	}
	tb.Cleanup(pool.Close)
	db := stdlib.OpenDB(*config.ConnConfig)
	defer func() { _ = db.Close() }()
	db.SetMaxOpenConns(1)
	provider, err := goose.NewProvider(goose.DialectPostgres, db, os.DirFS("../../migrations"),
		goose.WithExcludeVersions([]int64{202609040001}))
	if err != nil {
		tb.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(tb.Context(), time.Minute)
	defer cancel()
	if _, err = provider.Up(ctx); err != nil {
		tb.Fatal(err)
	}

	return pool
}

func logoQueueSnapshot(t *testing.T, pool *pgxpool.Pool) [32]byte {
	t.Helper()
	var value string
	if err := pool.QueryRow(t.Context(), `SELECT coalesce(jsonb_agg(to_jsonb(entry) ORDER BY id)::text,'[]')
FROM university_logo_intents entry`).Scan(&value); err != nil {
		t.Fatal(err)
	}

	return sha256.Sum256([]byte(value))
}

//nolint:paralleltest // Сохраняем последовательность component-набора с миграциями.
func TestLogoQueueSchemaIsolation(t *testing.T) {
	foreignPool, localPool := testLogoPool(t), testLogoPool(t)
	var foreignSchema, localSchema string
	if err := foreignPool.QueryRow(t.Context(), "SELECT current_schema()").Scan(&foreignSchema); err != nil {
		t.Fatal(err)
	}
	if err := localPool.QueryRow(t.Context(), "SELECT current_schema()").Scan(&localSchema); err != nil {
		t.Fatal(err)
	}
	if foreignSchema == localSchema || !strings.HasPrefix(foreignSchema, "logo_test_") || !strings.HasPrefix(localSchema, "logo_test_") {
		t.Fatal("logo fixtures must own different schemas before writing data")
	}
	foreign, local := New(foreignPool), New(localPool)
	create := func(store *Postgres) domain.University {
		t.Helper()
		file := uuid.NewString()
		item, err := store.CreateUniversity(t.Context(), domain.University{
			Name:       "Logo isolation " + uuid.NewString(),
			Status:     domain.StatusDraft,
			CreatedBy:  uuid.NewString(),
			LogoFileID: &file,
		})
		if err != nil {
			t.Fatal(err)
		}

		return item
	}
	create(foreign)
	due := create(foreign)
	if _, err := foreignPool.Exec(t.Context(), `UPDATE university_logo_intents
SET applied_at=statement_timestamp(), next_attempt_at=statement_timestamp()-interval '1 second' WHERE id=$1`, due.ID); err != nil {
		t.Fatal(err)
	}
	before := logoQueueSnapshot(t, foreignPool)
	if _, found, err := local.ClaimLogoBinding(t.Context()); err != nil || found {
		t.Fatal("empty schema claimed a foreign ready binding", found, err)
	}
	if _, found, err := local.ClaimLogoReconciliation(t.Context()); err != nil || found {
		t.Fatal("empty schema claimed a foreign reconciliation", found, err)
	}
	owned := create(local)
	intent, found, err := local.ClaimLogoBinding(t.Context())
	if err != nil || !found || intent.UniversityID != owned.ID {
		t.Fatal("claim escaped the fixture schema", err)
	}
	if ok, completeErr := local.CompleteLogoBinding(t.Context(), intent); completeErr != nil || !ok {
		t.Fatal("could not complete the owned binding", completeErr)
	}
	if after := logoQueueSnapshot(t, foreignPool); after != before {
		t.Error("owned queue operations changed the neighboring schema")
	}
}
