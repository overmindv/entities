package repository

import (
	"encoding/json"
	"fmt"
	"net/url"
	"reflect"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/overmindv/entities/internal/domain"
)

//nolint:paralleltest // HTTP и EXPLAIN используют один backend собственной схемы.
func TestLongParentHTTP(t *testing.T) {
	for _, tc := range sparseCursorCases(New(nil)) {
		t.Run(tc.table, func(t *testing.T) {
			f := newDenseKeysetFixture(t, tc, 10000, 100)
			table := pgx.Identifier{tc.table}.Sanitize()
			column := pgx.Identifier{tc.keys[len(tc.keys)-2]}.Sanitize()
			topicTextExec(t, f, "UPDATE "+table+" SET "+column+"="+column+"||repeat('L',4096)")
			topicTextExec(t, f, "VACUUM (ANALYZE) "+table)
			var statistics, indexes json.RawMessage
			if err := f.pool.QueryRow(t.Context(), `SELECT jsonb_agg(to_jsonb(s) ORDER BY attname)
				FROM pg_stats s WHERE schemaname=$1 AND tablename=$2`, f.schema, tc.table).Scan(&statistics); err != nil {
				t.Fatal(err)
			}
			if err := f.pool.QueryRow(t.Context(), `SELECT jsonb_agg(jsonb_build_object(
				'name',i.relname,'definition',pg_get_indexdef(i.oid),'valid',x.indisvalid,'ready',x.indisready) ORDER BY i.relname)
				FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace
				JOIN pg_index x ON x.indrelid=c.oid JOIN pg_class i ON i.oid=x.indexrelid
				WHERE n.nspname=$1 AND c.relname=$2`, f.schema, tc.table).Scan(&indexes); err != nil {
				t.Fatal(err)
			}
			store := New(f.pool)
			handler := topicHandler(t, store)
			for _, public := range []bool{false, true} {
				if public && tc.table == string(domain.CatalogPrograms) {
					continue
				}
				reader, role, scope := store, searchAdminScope, searchAdminScope
				if public {
					reader, role, scope = store.PublicReads(), "", searchPublicScope
				}
				query := url.Values{tc.parentColumn: {tc.parent}, "limit": {"50"}, "cursor": {""}}
				first := denseKeysetHTTPPage(t, handler, tc.table, query, role)
				longParentHTTPNames(t, first)
				ids := denseKeysetPageIDs(t, first)
				if len(ids) != 50 || ids[len(ids)-1] != tc.prefix+"000000005000" || first.Next == "" {
					t.Fatal("long-key HTTP did not produce the expected midpoint cursor")
				}
				query.Set("limit", "20")
				query.Set("cursor", first.Next)
				expected := make([]string, 20)
				for i := range expected {
					expected[i] = fmt.Sprintf("%s%012d", tc.prefix, (i+51)*100)
				}
				second := denseKeysetHTTPPage(t, handler, tc.table, query, role)
				longParentHTTPNames(t, second)
				if !reflect.DeepEqual(expected, denseKeysetPageIDs(t, second)) || second.Next == "" {
					t.Fatal("long-key HTTP continuation changed ordered parent IDs")
				}
				position, err := searchPosition(t.Context(), f, tc.table, ids[len(ids)-1])
				if err != nil || len(position.Name) <= 1024 {
					t.Fatal("long-key fixture did not exceed the short index boundary", err)
				}
				options := domain.ListOptions{
					Limit:      20,
					CursorPage: true,
					After:      &position,
				}
				statement := denseKeysetPage(reader, tc, options)
				before := searchPreparedCounts(t, f, statement)
				for range 12 {
					page := denseKeysetHTTPPage(t, handler, tc.table, query, role)
					if !reflect.DeepEqual(expected, denseKeysetPageIDs(t, page)) {
						t.Fatal("prepared long-key HTTP changed ordered parent IDs")
					}
				}
				after := searchPreparedCounts(t, f, statement)
				if after.Name != before.Name || after.Custom-before.Custom+after.Generic-before.Generic != 12 {
					t.Fatal("long-key HTTP did not execute the expected prepared statement")
				}
				plan := searchExplainPrepared(t, f, statement, after)
				var parsed []struct{ Plan cursorPlan }
				if err = json.Unmarshal(plan, &parsed); err != nil || len(parsed) != 1 {
					t.Fatal("invalid long parent HTTP plan", err)
				}
				explained := searchPreparedCounts(t, f, statement)
				if explained.Name != after.Name || explained.Custom-after.Custom+explained.Generic-after.Generic != 1 {
					t.Fatal("long-key EXPLAIN did not use the measured statement")
				}
				sql, args := statement.Sql()
				record, err := json.Marshal(struct {
					Table                    string
					Scope                    string
					Query                    string
					Args                     []any
					Statistics               json.RawMessage
					Indexes                  json.RawMessage
					Plan                     json.RawMessage
					Before, After, Explained searchPlanCounts
				}{
					Table:      tc.table,
					Scope:      scope,
					Query:      sql,
					Args:       args,
					Statistics: statistics,
					Indexes:    indexes,
					Plan:       plan,
					Before:     before,
					After:      after,
					Explained:  explained,
				})
				if err != nil {
					t.Fatal(err)
				}
				t.Logf("LONG_PARENT_HTTP %s", record)
			}
		})
	}
}

func longParentHTTPNames(t *testing.T, page cursorPageBody) {
	t.Helper()
	for _, data := range page.Items {
		var item cursorItem
		if err := json.Unmarshal(data, &item); err != nil {
			t.Fatal(err)
		}
		if item.Name != "Same name"+strings.Repeat("L", 4096) && item.Title != "Same name"+strings.Repeat("L", 4096) {
			t.Fatal("HTTP changed the complete long name")
		}
	}
}
