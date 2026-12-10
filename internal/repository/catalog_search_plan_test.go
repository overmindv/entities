package repository

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"testing"

	pg "github.com/go-jet/jet/v2/postgres"
	"github.com/jackc/pgx/v5"
	"github.com/overmindv/entities/internal/domain"
)

const (
	searchBaselinePhase   = "baseline"
	searchSeparatePhase   = "separate"
	searchCombinedPhase   = "combined"
	searchCommonNeedle    = "Catalog"
	searchRareNeedle      = "rarexyz"
	searchLongNeedle      = "longneedle"
	searchAfterMode       = "cursor_after"
	searchLateMode        = "cursor_late"
	searchLegacyMode      = "legacy"
	searchCursorMode      = "cursor"
	searchAdminScope      = "admin"
	searchPublicScope     = "public"
	searchNameColumn      = "name"
	searchTitleColumn     = "title"
	searchInjectionNeedle = "' OR true --"
)

func searchNeedles() []string {
	return []string{searchCommonNeedle, searchRareNeedle, "missingneedle", "a", "ca", "алгоритм", "100%",
		"under_score", `path\name`, `a\_%`, "aliasneedle", searchLongNeedle}
}

type searchPlanCounts struct {
	Name    string
	Generic int64
	Custom  int64
}

func searchPreparedCounts(tb testing.TB, f *cursorFixture, statement pg.Statement) searchPlanCounts {
	tb.Helper()
	query, _ := statement.Sql()
	var counts searchPlanCounts
	if err := f.pool.QueryRow(tb.Context(), `SELECT name,generic_plans,custom_plans FROM pg_prepared_statements
		WHERE statement=$1`, query).Scan(&counts.Name, &counts.Generic, &counts.Custom); err != nil {
		tb.Fatal("measured statement was not prepared on this connection", err)
	}

	return counts
}

func searchExplainPrepared(tb testing.TB, f *cursorFixture, statement pg.Statement, counts searchPlanCounts) json.RawMessage {
	tb.Helper()
	connection, err := f.pool.Acquire(tb.Context())
	if err != nil {
		tb.Fatal(err)
	}
	defer connection.Release()
	_, args := statement.Sql()
	literals := make([]string, len(args))
	for i, arg := range args {
		var value *string
		switch typed := arg.(type) {
		case nil:
		case string:
			value = &typed
		case int64:
			text := strconv.FormatInt(typed, 10)
			value = &text
		case int32:
			text := strconv.FormatInt(int64(typed), 10)
			value = &text
		case int:
			text := strconv.Itoa(typed)
			value = &text
		case bool:
			text := strconv.FormatBool(typed)
			value = &text
		default:
			tb.Fatal("unsupported search benchmark parameter type")
		}
		// PostgreSQL экранирует значение; имя берется из каталога этой же сессии.
		if err := connection.QueryRow(tb.Context(), "SELECT quote_nullable($1::text)", value).Scan(&literals[i]); err != nil {
			tb.Fatal(err)
		}
	}
	query := "EXPLAIN (ANALYZE, BUFFERS, FORMAT JSON) EXECUTE " + pgx.Identifier{counts.Name}.Sanitize()
	if len(literals) != 0 {
		query += "(" + strings.Join(literals, ",") + ")"
	}
	var plan json.RawMessage
	if err := connection.QueryRow(tb.Context(), query, pgx.QueryExecModeSimpleProtocol).Scan(&plan); err != nil {
		tb.Fatal("explain measured prepared statement", err)
	}

	return plan
}

func searchPosition(ctx context.Context, f *cursorFixture, caseName, id string) (domain.CatalogPosition, error) {
	kind, _, _ := strings.Cut(caseName, "/")
	column, ordering := searchNameColumn, "0"
	switch kind {
	case string(domain.CatalogUniversities), string(domain.CatalogPrograms), string(domain.CatalogCourses):
	case string(domain.CatalogTopics):
		column, ordering = searchTitleColumn, "order_index"
	default:
		return domain.CatalogPosition{}, fmt.Errorf("unknown catalog position table")
	}
	query := "SELECT " + pgx.Identifier{column}.Sanitize() + ",id," + ordering + " FROM " + pgx.Identifier{kind}.Sanitize() + " WHERE id=$1"
	var position domain.CatalogPosition
	err := f.pool.QueryRow(ctx, query, id).Scan(&position.Name, &position.ID, &position.OrderIndex)

	return position, err
}

func searchWriteClean(tb testing.TB, f *cursorFixture, kind string) {
	tb.Helper()
	if _, err := f.pool.Exec(tb.Context(), "VACUUM (INDEX_CLEANUP ON) "+pgx.Identifier{kind}.Sanitize()); err != nil {
		tb.Fatal(err)
	}
	var pending int64
	qualified := pgx.Identifier{f.schema, kind}.Sanitize()
	if err := f.pool.QueryRow(tb.Context(), `SELECT coalesce(sum(gin_clean_pending_list(i.indexrelid)),0)
		FROM pg_index i JOIN pg_class c ON c.oid=i.indexrelid JOIN pg_am a ON a.oid=c.relam
		WHERE i.indrelid=to_regclass($1) AND a.amname='gin'`, qualified).Scan(&pending); err != nil || pending != 0 {
		tb.Fatal("GIN pending list was not cleared before isolated write sample", pending, err)
	}
}

//nolint:paralleltest // Concurrent partial-индексы ожидают снимки других тестов.
func TestCatalogSearchExplainPreparedSession(t *testing.T) {
	f := newSearchFixture(t, 1000)
	reader := New(f.pool)
	position, err := searchPosition(t.Context(), f, string(domain.CatalogUniversities), cursorUniversity)
	if err != nil {
		t.Fatal(err)
	}
	for _, keyset := range []bool{false, true} {
		for _, needle := range []string{searchCommonNeedle, "' OR true -- \\"} {
			options := domain.ListOptions{
				Search:     needle,
				Limit:      20,
				CursorPage: keyset,
			}
			if keyset {
				options.After = &position
			}
			for range 25 {
				if _, loadErr := reader.ListUniversities(t.Context(), options); loadErr != nil {
					t.Fatal(loadErr)
				}
			}
			statement := reader.universityPage(options)
			before := searchPreparedCounts(t, f, statement)
			plan := searchExplainPrepared(t, f, statement, before)
			after := searchPreparedCounts(t, f, statement)
			if before.Name != after.Name || after.Custom-before.Custom+after.Generic-before.Generic != 1 {
				t.Fatal("EXPLAIN did not execute the measured prepared statement")
			}
			var parsed []struct {
				Plan struct {
					Rows float64 `json:"Actual Rows"`
				}
			}
			if decodeErr := json.Unmarshal(plan, &parsed); decodeErr != nil || len(parsed) != 1 {
				t.Fatal("invalid prepared statement plan", decodeErr)
			}
			if needle != searchCommonNeedle && parsed[0].Plan.Rows != 0 {
				t.Error("literal search changed meaning in EXPLAIN EXECUTE")
			}
		}
	}
	f.pool.Reset()
	resetOptions := domain.ListOptions{
		Search: searchCommonNeedle,
		Limit:  20,
	}
	if _, resetErr := reader.ListUniversities(t.Context(), resetOptions); resetErr != nil {
		t.Fatal(resetErr)
	}
	resetCounts := searchPreparedCounts(t, f, reader.universityPage(resetOptions))
	if resetCounts.Custom+resetCounts.Generic != 1 {
		t.Fatal("previous phase prepared history survived pool reset")
	}
	setSearchIndexes(t, f, searchCombinedPhase)
	transaction, err := f.pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	_, writeErr := transaction.Exec(t.Context(), `INSERT INTO universities(name,short_name,status,created_by,updated_by)
		SELECT 'Rollback'||n,'Alias'||n,'draft',$1,$1 FROM generate_series(1,100) AS n`, cursorActor)
	rollbackErr := transaction.Rollback(t.Context())
	if writeErr != nil || rollbackErr != nil {
		t.Fatal(writeErr, rollbackErr)
	}
	searchWriteClean(t, f, string(domain.CatalogUniversities))
}
