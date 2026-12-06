package repository

import (
	"context"
	"fmt"
	"os"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/overmindv/entities/internal/domain"
	"github.com/pressly/goose/v3"
)

func newSearchFixture(tb testing.TB, count int) *cursorFixture {
	tb.Helper()
	f := newCursorFixture(tb, false)
	config := f.pool.Config().Copy()
	config.MaxConns = 1
	single, err := pgxpool.NewWithConfig(tb.Context(), config)
	if err != nil {
		tb.Fatal(err)
	}
	tb.Cleanup(single.Close)
	f.pool = single
	database := stdlib.OpenDB(*f.pool.Config().ConnConfig)
	defer func() { _ = database.Close() }()
	provider, err := goose.NewProvider(goose.DialectPostgres, database, os.DirFS("../../migrations"),
		goose.WithAllowOutofOrder(true), goose.WithExcludeVersions([]int64{202609040001}))
	if err != nil {
		tb.Fatal(err)
	}
	if _, err = provider.UpTo(tb.Context(), 202612050001); err != nil {
		tb.Fatal(err)
	}
	if _, err = f.pool.Exec(tb.Context(), "CREATE EXTENSION IF NOT EXISTS pg_trgm WITH SCHEMA public"); err != nil {
		tb.Fatal(err)
	}
	for i, kind := range []string{string(domain.CatalogUniversities), string(domain.CatalogPrograms), string(domain.CatalogCourses), string(domain.CatalogTopics)} {
		seedSearchTable(tb, f, kind, i+1, count)
	}

	return f
}

func seedSearchTable(tb testing.TB, f *cursorFixture, kind string, prefix, count int) {
	tb.Helper()
	columns, values := "id,name,status,created_by,updated_by,deleted_at", "id,label,state,actor,actor,removed"
	switch kind {
	case string(domain.CatalogUniversities):
		columns += ",short_name"
		values += ",CASE WHEN n%2011=0 THEN 'aliasneedle '||n ELSE 'C'||n END"
	case string(domain.CatalogPrograms):
		columns += ",university_id"
		values += ",('11000000-0000-4000-8000-'||lpad((((n-1)%100)+1)::text,12,'0'))::uuid"
	case string(domain.CatalogCourses):
		columns += ",program_id,slug"
		values += ",('22000000-0000-4000-8000-'||lpad((((n-1)%100)+1)::text,12,'0'))::uuid,'search-'||n"
	case string(domain.CatalogTopics):
		columns = "id,title,status,created_by,updated_by,deleted_at,course_id,slug,order_index,parent_topic_id"
		values += ",('33000000-0000-4000-8000-'||lpad((((n-1)%100)+1)::text,12,'0'))::uuid,'search-'||n,n/1000," +
			"CASE WHEN n>100 THEN ('44000000-0000-4000-8000-'||lpad((((n-1)%100)+1)::text,12,'0'))::uuid END"
	default:
		tb.Fatal("unknown search fixture table")
	}
	query := fmt.Sprintf(`WITH sample AS (
		SELECT n, ($2||lpad(n::text,12,'0'))::uuid AS id,
			'Catalog '||lpad(n::text,6,'0')||CASE
			WHEN n%%997=0 THEN CASE WHEN $3 OR ($4 AND n%%1994=0) THEN repeat('long ',800)
				ELSE (SELECT string_agg(md5(n::text||'-'||g::text),'') FROM generate_series(1,128) AS g) END||' longneedle'
			WHEN n%%10000 IN (7701,7779) THEN ' rarexyz'
			WHEN n%%2003=0 THEN ' АЛГОРИТМ'
			WHEN n%%1999=0 THEN ' 100%% SQL'
			WHEN n%%1997=0 THEN ' under_score'
			WHEN n%%1993=0 THEN E' path\\name'
			WHEN n%%1987=0 THEN E' a\\_%%'
			ELSE '' END AS label,
			(CASE WHEN n<=4 THEN 'active' WHEN $4 AND n%%997=0 AND n%%1994<>0 THEN 'draft'
				WHEN n%%19=0 THEN 'hidden' WHEN n%%19=1 THEN 'draft'
				WHEN n%%19=2 THEN 'archived' ELSE 'active' END)::catalog_status AS state,
			'ffffffff-ffff-4fff-8fff-ffffffffffff'::uuid AS actor,
			CASE WHEN n>4 AND n%%53=0 THEN statement_timestamp() END AS removed
		FROM generate_series(1,$1) AS n
	) INSERT INTO %s (%s) SELECT %s FROM sample`, pgx.Identifier{kind}.Sanitize(), columns, values)
	uuidPrefix := fmt.Sprintf("%d%d000000-0000-4000-8000-", prefix, prefix)
	if _, err := f.pool.Exec(tb.Context(), query, count, uuidPrefix, prefix <= 2, prefix == 4); err != nil {
		tb.Fatal("seed search fixture", kind, err)
	}
	if _, err := f.pool.Exec(tb.Context(), "VACUUM (ANALYZE) "+pgx.Identifier{kind}.Sanitize()); err != nil {
		tb.Fatal(err)
	}
}

func searchIndexes(combined bool) []string {
	statements := []string{
		"CREATE INDEX programs_search_idx ON programs USING gin (name public.gin_trgm_ops) WHERE deleted_at IS NULL",
		"CREATE INDEX courses_search_idx ON courses USING gin (name public.gin_trgm_ops) WHERE deleted_at IS NULL",
		"CREATE INDEX topics_search_idx ON topics USING gin (title public.gin_trgm_ops) WHERE deleted_at IS NULL",
	}
	if combined {
		return append(statements, "CREATE INDEX universities_search_idx ON universities USING gin (lower(name) public.gin_trgm_ops, lower(short_name) public.gin_trgm_ops) WHERE deleted_at IS NULL")
	}

	return append(statements,
		"CREATE INDEX universities_name_search_idx ON universities USING gin (lower(name) public.gin_trgm_ops) WHERE deleted_at IS NULL",
		"CREATE INDEX universities_short_search_idx ON universities USING gin (lower(short_name) public.gin_trgm_ops) WHERE deleted_at IS NULL")
}

func setSearchIndexes(tb testing.TB, f *cursorFixture, phase string) {
	tb.Helper()
	var schema string
	if err := f.pool.QueryRow(tb.Context(), "SELECT current_schema()").Scan(&schema); err != nil || schema != f.schema {
		tb.Fatal("search benchmark requires its owned fixture schema", err)
	}
	for _, name := range []string{"programs_search_idx", "courses_search_idx", "topics_search_idx", "universities_search_idx",
		"universities_name_search_idx", "universities_short_search_idx"} {
		if _, err := f.pool.Exec(tb.Context(), "DROP INDEX IF EXISTS "+pgx.Identifier{f.schema, name}.Sanitize()); err != nil {
			tb.Fatal(err)
		}
	}
	if phase != searchBaselinePhase {
		for _, statement := range searchIndexes(phase == searchCombinedPhase) {
			if _, err := f.pool.Exec(tb.Context(), statement); err != nil {
				tb.Fatal(err)
			}
		}
	}
	for _, kind := range []string{string(domain.CatalogUniversities), string(domain.CatalogPrograms), string(domain.CatalogCourses), string(domain.CatalogTopics)} {
		if _, err := f.pool.Exec(tb.Context(), "VACUUM (ANALYZE) "+pgx.Identifier{kind}.Sanitize()); err != nil {
			tb.Fatal(err)
		}
	}
}

func searchIndexBytes(ctx context.Context, f *cursorFixture) (int64, error) {
	var size int64
	err := f.pool.QueryRow(ctx, `SELECT coalesce(sum(pg_relation_size(c.oid)),0) FROM pg_class c
		JOIN pg_namespace n ON n.oid=c.relnamespace WHERE n.nspname=$1 AND c.relname LIKE '%_search_idx'`, f.schema).Scan(&size)

	return size, err
}
