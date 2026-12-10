package repository

import (
	"encoding/json"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/overmindv/entities/internal/domain"
)

//nolint:paralleltest // HTTP и prepared statement используют один backend собственной схемы.
func TestDenseKeysetRareHTTP(t *testing.T) {
	for _, tc := range sparseCursorCases(New(nil)) {
		t.Run(tc.table, func(t *testing.T) {
			f := newDenseKeysetFixture(t, tc, 100000, 100)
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
				query := url.Values{
					tc.parentColumn: {tc.parent},
					"limit":         {"50"},
					"cursor":        {""},
				}
				first := denseKeysetHTTPPage(t, handler, tc.table, query, role)
				ids := denseKeysetPageIDs(t, first)
				if len(ids) != 50 || ids[len(ids)-1] != tc.prefix+"000000050000" || first.Next == "" {
					t.Fatal("HTTP did not produce the expected midpoint cursor")
				}
				query.Set("limit", "20")
				query.Set("cursor", first.Next)
				expected := sparseCursorIDs(tc, 100)[:20]
				second := denseKeysetHTTPPage(t, handler, tc.table, query, role)
				if !reflect.DeepEqual(expected, denseKeysetPageIDs(t, second)) || second.Next == "" {
					t.Fatal("HTTP continuation changed ordered rare-parent IDs")
				}
				position, err := searchPosition(t.Context(), f, tc.table, ids[len(ids)-1])
				if err != nil {
					t.Fatal(err)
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
						t.Fatal("prepared HTTP continuation changed ordered IDs")
					}
				}
				after := searchPreparedCounts(t, f, statement)
				if after.Name != before.Name || after.Custom-before.Custom+after.Generic-before.Generic != 12 {
					t.Fatal("HTTP did not execute the expected prepared statement")
				}
				plan := searchExplainPrepared(t, f, statement, after)
				var parsed []struct {
					Plan cursorPlan
				}
				if err = json.Unmarshal(plan, &parsed); err != nil || len(parsed) != 1 {
					t.Fatal("invalid HTTP keyset plan", err)
				}
				if !cursorPlanHasParentBoundary(parsed[0].Plan, tc) || sparseCursorScanRows(parsed[0].Plan) > 63 {
					t.Fatal("dense HTTP continuation lost its parent seek or exceeded the scan budget")
				}
				explained := searchPreparedCounts(t, f, statement)
				if explained.Name != after.Name || explained.Custom-after.Custom+explained.Generic-after.Generic != 1 {
					t.Fatal("HTTP EXPLAIN did not use the same prepared statement")
				}
				var statistics json.RawMessage
				if err = f.pool.QueryRow(t.Context(), `SELECT jsonb_agg(to_jsonb(s) ORDER BY attname)
					FROM pg_stats s WHERE schemaname=$1 AND tablename=$2`, f.schema, tc.table).Scan(&statistics); err != nil {
					t.Fatal(err)
				}
				sql, args := statement.Sql()
				record, marshalErr := json.Marshal(struct {
					Table      string
					Scope      string
					Query      string
					Args       []any
					Statistics json.RawMessage
					Plan       json.RawMessage
					Before     searchPlanCounts
					After      searchPlanCounts
					Explained  searchPlanCounts
				}{
					Table:      tc.table,
					Scope:      scope,
					Query:      sql,
					Args:       args,
					Statistics: statistics,
					Plan:       plan,
					Before:     before,
					After:      after,
					Explained:  explained,
				})
				if marshalErr != nil {
					t.Fatal(marshalErr)
				}
				t.Logf("HTTP_DENSE_PLAN %s", record)
			}
		})
	}
}

func denseKeysetHTTPPage(t *testing.T, handler http.Handler, kind string, query url.Values, role string) cursorPageBody {
	t.Helper()
	body := topicRequest(t, handler, cursorActor, role, http.MethodGet, "/v1/"+kind+"?"+query.Encode(), nil, http.StatusOK)
	var page cursorPageBody
	if err := json.Unmarshal(body, &page); err != nil {
		t.Fatal(err)
	}

	return page
}

func denseKeysetPageIDs(t *testing.T, page cursorPageBody) []string {
	t.Helper()
	ids := make([]string, len(page.Items))
	for i, data := range page.Items {
		var item cursorItem
		if err := json.Unmarshal(data, &item); err != nil || item.ID == "" {
			t.Fatal("invalid HTTP keyset item", err)
		}
		ids[i] = item.ID
	}

	return ids
}

//nolint:paralleltest // Подтесты читают одну схему и один prepared backend.
func TestDenseKeysetCompleteBoundary(t *testing.T) {
	const (
		earlierName  = "earlier-name"
		earlierOrder = "earlier-order"
	)
	for _, tc := range sparseCursorCases(New(nil)) {
		t.Run(tc.table, func(t *testing.T) {
			f := newDenseKeysetFixture(t, tc, 100, 10)
			anchorID := tc.prefix + "000000000050"
			position, err := searchPosition(t.Context(), f, tc.table, anchorID)
			if err != nil {
				t.Fatal(err)
			}
			for _, public := range []bool{false, true} {
				if public && tc.table == string(domain.CatalogPrograms) {
					continue
				}
				store := New(f.pool)
				if public {
					store = store.PublicReads()
				}
				for _, move := range []string{"exact", earlierName, "later-name", earlierOrder} {
					if move == earlierOrder && tc.table != string(domain.CatalogTopics) {
						continue
					}
					boundary := position
					switch move {
					case earlierName:
						boundary.Name = "A"
					case "later-name":
						boundary.Name = "Z"
					case earlierOrder:
						boundary.OrderIndex--
					}
					options := domain.ListOptions{
						Limit:      20,
						CursorPage: true,
						After:      &boundary,
					}
					expected := denseKeysetLoad(t, f, tc, denseKeysetReference(store, tc, options))
					actual := denseKeysetLoad(t, f, tc, denseKeysetPage(store, tc, options))
					if !reflect.DeepEqual(expected, actual) {
						t.Fatal("complete boundary changed ordered IDs", tc.table, public, move)
					}
					wantAnchor := move == earlierName || move == earlierOrder
					if slices.Contains(actual, anchorID) != wantAnchor {
						t.Fatal("boundary must exclude the full tuple, not the UUID alone", move)
					}
				}
			}
			column := pgx.Identifier{tc.keys[len(tc.keys)-2]}.Sanitize()
			table := pgx.Identifier{tc.table}.Sanitize()
			topicTextExec(t, f, "UPDATE "+table+" SET "+column+"='Z renamed' WHERE id=$1", anchorID)
			options := domain.ListOptions{
				Limit:      20,
				CursorPage: true,
				After:      &position,
			}
			expected := denseKeysetLoad(t, f, tc, denseKeysetReference(New(f.pool), tc, options))
			actual := denseKeysetLoad(t, f, tc, denseKeysetPage(New(f.pool), tc, options))
			if !reflect.DeepEqual(expected, actual) || !slices.Contains(actual, anchorID) {
				t.Fatal("renamed anchor was excluded by UUID instead of its full position")
			}
		})
	}
}

func TestDenseKeysetSQLScope(t *testing.T) {
	t.Parallel()
	for _, kind := range sparseCursorCases(New(nil)) {
		t.Run(kind.table, func(t *testing.T) {
			t.Parallel()
			for _, public := range []bool{false, true} {
				store := New(nil)
				if public {
					store = store.PublicReads()
				}
				for _, parent := range []string{kind.parent, ""} {
					tc := kind
					tc.parent = parent
					for _, name := range []string{"Same name", strings.Repeat("a", 1024), strings.Repeat("a", 1025),
						strings.Repeat("\u0436", 512), strings.Repeat("\u0436", 513)} {
						position := domain.CatalogPosition{
							Name: name,
							ID:   tc.prefix + "000000000050",
						}
						for _, after := range []*domain.CatalogPosition{nil, &position} {
							options := domain.ListOptions{
								Limit:      20,
								CursorPage: true,
								After:      after,
								Search:     "literal%_",
							}
							query, args := denseKeysetPage(store, tc, options).Sql()
							old, oldArgs := denseKeysetReference(store, tc, options).Sql()
							changed := after != nil && parent != "" && len(name) <= 1024
							if !changed {
								if query != old || !reflect.DeepEqual(args, oldArgs) {
									t.Fatal("SQL outside the short scoped continuation changed", tc.table, public, len(name), parent)
								}
							} else if query == old || strings.Count(query, ">=") != 1 || len(args) != len(oldArgs)+len(tc.keys) {
								t.Fatal("inclusive boundary must be limited to the short branch")
							}
						}
					}
				}
			}
		})
	}
}
