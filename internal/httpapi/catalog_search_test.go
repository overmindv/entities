package httpapi

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/overmindv/entities/internal/domain"
	"github.com/overmindv/entities/internal/service"
)

func TestCatalogSearchHTTPCursorAndLegacy(t *testing.T) {
	t.Parallel()
	for _, search := range []string{"100%", "a_b", `path\name`, "Алгоритм"} {
		t.Run(search, func(t *testing.T) {
			t.Parallel()
			store := &catalogPageStore{}
			mux := http.NewServeMux()
			catalog := service.New(store)
			if err := Register(mux, catalog, catalog, "", slog.New(slog.NewTextHandler(io.Discard, nil))); err != nil {
				t.Fatal(err)
			}
			request := func(query string) *httptest.ResponseRecorder {
				response := httptest.NewRecorder()
				mux.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/v1/universities?"+query, nil))

				return response
			}
			query := url.Values{"search": {search}, "limit": {"1"}, "cursor": {""}}
			first := request(query.Encode())
			var page domain.CatalogPage[domain.University]
			if err := json.Unmarshal(first.Body.Bytes(), &page); err != nil || first.Code != 200 || len(page.Items) != 1 || page.NextCursor == "" {
				t.Fatal(first.Code, page, err)
			}
			query.Set("cursor", page.NextCursor)
			last := request(query.Encode())
			if err := json.Unmarshal(last.Body.Bytes(), &page); err != nil || last.Code != 200 || len(page.Items) != 0 || page.NextCursor != "" {
				t.Fatal(last.Code, page, err)
			}
			query.Set("search", search+"x")
			before := store.reads
			if changed := request(query.Encode()); changed.Code != 400 || store.reads != before {
				t.Fatal("different search cursor reached storage", changed.Code, store.reads, before)
			}
			query.Del("cursor")
			query.Set("search", search)
			legacy := request(query.Encode())
			var items []domain.University
			if err := json.Unmarshal(legacy.Body.Bytes(), &items); err != nil || legacy.Code != 200 || legacy.Header().Get("Cache-Control") != expectedNoStore {
				t.Fatal(legacy.Code, err)
			}
		})
	}
}
