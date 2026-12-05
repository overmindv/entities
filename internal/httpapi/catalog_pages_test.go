package httpapi

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/overmindv/entities/internal/domain"
	"github.com/overmindv/entities/internal/service"
)

type catalogPageStore struct {
	service.Store
	reads int
}

func (s *catalogPageStore) ListUniversities(_ context.Context, options domain.ListOptions) ([]domain.University, error) {
	s.reads++
	if options.After != nil {
		return []domain.University{}, nil
	}

	return []domain.University{{
		ID:   uuid.NewString(),
		Name: "A",
	}, {
		ID:   uuid.NewString(),
		Name: "B",
	}}, nil
}

func TestCatalogPageHTTPValidation(t *testing.T) {
	t.Parallel()
	for _, path := range []string{"universities", "programs", "courses", "topics"} {
		t.Run(path, func(t *testing.T) {
			t.Parallel()
			store := &catalogPageStore{}
			mux := http.NewServeMux()
			catalog := service.New(store)
			if err := Register(mux, catalog, catalog, "", slog.New(slog.NewTextHandler(io.Discard, nil))); err != nil {
				t.Fatal(err)
			}
			queries := []string{
				"cursor=!", "cursor=%ZZ", "cursor=&cursor=x", "cursor=&limit=0", "cursor=&limit=201",
				"cursor=&limit=bad", "cursor=&offset=0", "cursor=&status=unknown", "cursor=&search=a&search=b",
				"cursor=" + strings.Repeat("x", domain.MaxCatalogCursorBytes+1),
				"cursor=&limit=", "cursor=&limit=1&limit=2", "cursor=&search=%00", "cursor=&search=%FF",
				"cursor=&search=" + strings.Repeat("a", 1025),
			}
			parent := map[string]string{"programs": "university_id", "courses": "program_id", "topics": "course_id"}[path]
			if parent != "" {
				queries = append(queries, "cursor=&"+parent+"=invalid", "cursor=&"+parent+"=&"+parent+"=")
			}
			for i, query := range queries {
				response := httptest.NewRecorder()
				mux.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/v1/"+path+"?"+query, nil))
				if response.Code != http.StatusBadRequest || response.Header().Get("Cache-Control") != "no-store" {
					t.Error("malformed page was accepted or cacheable", i, response.Code)
				}
			}
			if store.reads != 0 {
				t.Error("invalid pagination reached storage")
			}
		})
	}
}

func TestCatalogPageHTTPEnvelopeAndLegacyArray(t *testing.T) {
	t.Parallel()
	store := &catalogPageStore{}
	mux := http.NewServeMux()
	catalog := service.New(store)
	if err := Register(mux, catalog, catalog, "", slog.New(slog.NewTextHandler(io.Discard, nil))); err != nil {
		t.Fatal(err)
	}
	first := httptest.NewRecorder()
	mux.ServeHTTP(first, httptest.NewRequest(http.MethodGet, "/v1/universities?cursor=&limit=1", nil))
	var page domain.CatalogPage[domain.University]
	if err := json.Unmarshal(first.Body.Bytes(), &page); err != nil || first.Code != http.StatusOK || len(page.Items) != 1 || page.NextCursor == "" {
		t.Fatal("first keyset page is not an envelope", err)
	}
	next := httptest.NewRecorder()
	mux.ServeHTTP(next, httptest.NewRequest(http.MethodGet, "/v1/universities?cursor="+url.QueryEscape(page.NextCursor)+"&limit=1", nil))
	if err := json.Unmarshal(next.Body.Bytes(), &page); err != nil || next.Code != http.StatusOK || len(page.Items) != 0 || page.NextCursor != "" {
		t.Fatal("last keyset page did not end traversal", err)
	}
	legacy := httptest.NewRecorder()
	mux.ServeHTTP(legacy, httptest.NewRequest(http.MethodGet, "/v1/universities?offset=0&limit=1", nil))
	var items []domain.University
	if err := json.Unmarshal(legacy.Body.Bytes(), &items); err != nil || legacy.Code != http.StatusOK {
		t.Fatal("legacy array was changed", err)
	}
}
