package repository

import (
	"encoding/json"
	"net/http"
	"net/url"
	"reflect"
	"sort"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/overmindv/entities/internal/domain"
)

//nolint:paralleltest // Проверяет создание и публикацию в собственных схемах.
func TestDenseKeysetHTTPInputs(t *testing.T) {
	for _, tc := range sparseCursorCases(New(nil)) {
		t.Run(tc.table, func(t *testing.T) {
			f := newDenseKeysetFixture(t, tc, 0, 0)
			handler := topicHandler(t, New(f.pool))
			ids := make([]string, 0, 2)
			for range 2 {
				payload := map[string]any{
					tc.parentColumn: tc.parent,
					"name":          "Same name",
					"status":        domain.StatusActive,
				}
				switch tc.table {
				case string(domain.CatalogPrograms):
					payload["status"] = domain.StatusDraft
				case string(domain.CatalogCourses):
					payload["slug"] = uuid.NewString()
				default:
					delete(payload, "name")
					payload["title"], payload["slug"] = "Same name", uuid.NewString()
				}
				data, err := json.Marshal(payload)
				if err != nil {
					t.Fatal(err)
				}
				body := topicRequest(t, handler, cursorActor, searchAdminScope, http.MethodPost, "/v1/"+tc.table,
					data, http.StatusCreated)
				var item cursorItem
				if err = json.Unmarshal(body, &item); err != nil || item.ID == "" {
					t.Fatal("HTTP fixture creation failed", err)
				}
				ids = append(ids, item.ID)
			}
			sort.Strings(ids)
			query := url.Values{tc.parentColumn: {tc.parent}, "limit": {"1"}, "cursor": {""}}
			actual := denseKeysetHTTPIDs(t, handler, tc.table, query, searchAdminScope)
			if !reflect.DeepEqual(actual, ids) {
				t.Fatal("draft/active duplicate names changed keyset order")
			}
			public := denseKeysetHTTPIDs(t, handler, tc.table, query, "")
			if tc.table == string(domain.CatalogPrograms) {
				if len(public) != 0 {
					t.Fatal("draft programs leaked to public keyset")
				}
				for i, id := range ids {
					status := http.StatusOK
					if i == 1 {
						status = http.StatusConflict
					}
					topicRequest(t, handler, cursorActor, searchAdminScope, http.MethodPatch, "/v1/programs/"+id+"/status",
						[]byte(`{"status":"active"}`), status)
				}
			} else if !reflect.DeepEqual(public, ids) {
				t.Fatal("public duplicate names changed keyset order")
			}
		})
	}
}

func denseKeysetHTTPIDs(t *testing.T, handler http.Handler, kind string, query url.Values, role string) []string {
	t.Helper()
	query.Set("cursor", "")
	var ids []string
	for range 5 {
		body := topicRequest(t, handler, cursorActor, role, http.MethodGet, "/v1/"+kind+"?"+query.Encode(), nil, http.StatusOK)
		var page cursorPageBody
		if err := json.Unmarshal(body, &page); err != nil {
			t.Fatal(err)
		}
		for _, data := range page.Items {
			var item cursorItem
			if err := json.Unmarshal(data, &item); err != nil {
				t.Fatal(err)
			}
			ids = append(ids, item.ID)
		}
		if page.Next == "" {
			return ids
		}
		query.Set("cursor", page.Next)
	}
	t.Fatal("HTTP cursor traversal did not terminate")

	return nil
}

//nolint:paralleltest // Страницы проходят один неизменный набор собственной схемы.
func TestDenseKeysetMixedKeys(t *testing.T) {
	for _, tc := range sparseCursorCases(New(nil)) {
		t.Run(tc.table, func(t *testing.T) {
			f := newDenseKeysetFixture(t, tc, 100, 10)
			column := pgx.Identifier{tc.keys[len(tc.keys)-2]}.Sanitize()
			table := pgx.Identifier{tc.table}.Sanitize()
			topicTextExec(t, f, "UPDATE "+table+" SET "+column+"="+column+"||repeat('L',4096) WHERE (right(id::text,12)::int/10)%2=0")
			for _, public := range []bool{false, true} {
				if public && tc.table == string(domain.CatalogPrograms) {
					continue
				}
				store, role := New(f.pool), searchAdminScope
				if public {
					store, role = store.PublicReads(), ""
				}
				options := domain.ListOptions{
					Limit:      20,
					CursorPage: true,
				}
				expected := denseKeysetLoad(t, f, tc, denseKeysetReference(store, tc, options))
				query := url.Values{tc.parentColumn: {tc.parent}, "limit": {"3"}}
				actual := denseKeysetHTTPIDs(t, topicHandler(t, New(f.pool)), tc.table, query, role)
				if len(expected) != 10 || !reflect.DeepEqual(expected, actual) {
					t.Fatal("scoped traversal lost or repeated a short/long key", tc.table, public)
				}
			}
			anchorID := tc.prefix + "000000000050"
			if tc.table == string(domain.CatalogPrograms) {
				anchorID = tc.prefix + "000000000010"
				topicTextExec(t, f, "UPDATE programs SET status='active' WHERE id=$1 OR id=$2", anchorID, tc.prefix+"000000000020")
				query := url.Values{tc.parentColumn: {tc.parent}, "limit": {"1"}}
				if actual := denseKeysetHTTPIDs(t, topicHandler(t, New(f.pool)), tc.table, query, ""); !reflect.DeepEqual(actual, []string{anchorID, tc.prefix + "000000000020"}) {
					t.Fatal("public program continuation lost the long active row")
				}
			}
			position, err := searchPosition(t.Context(), f, tc.table, anchorID)
			if err != nil {
				t.Fatal(err)
			}
			options := domain.ListOptions{
				Limit:      20,
				CursorPage: true,
				After:      &position,
			}
			publicStore := New(f.pool).PublicReads()
			if ids := denseKeysetLoad(t, f, tc, denseKeysetPage(publicStore, tc, options)); len(ids) == 0 {
				t.Fatal("visibility fixture has no continuation before hiding the ancestor")
			}
			topicTextExec(t, f, "UPDATE universities SET status='hidden' WHERE id=$1", cursorSparseUniversity)
			if expected := denseKeysetLoad(t, f, tc, denseKeysetReference(publicStore, tc, options)); len(expected) != 0 {
				t.Fatal("hidden-ancestor reference unexpectedly returned rows")
			}
			if actual := denseKeysetLoad(t, f, tc, denseKeysetPage(publicStore, tc, options)); len(actual) != 0 {
				t.Fatal("short or long continuation leaked rows under a hidden ancestor")
			}
		})
	}
}
