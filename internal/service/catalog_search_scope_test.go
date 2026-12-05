package service

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/overmindv/entities/internal/apperror"
	"github.com/overmindv/entities/internal/domain"
)

func TestCatalogSearchLegacyScopeCompatibility(t *testing.T) {
	t.Parallel()
	parent := uuid.NewString()
	position := domain.CatalogPosition{
		Name: "Name",
		ID:   uuid.NewString(),
	}
	for _, search := range []string{"", "Algorithms", "Алгоритм", "O'Reilly", " bang! ", "%", "_", `\`, `a\_%`} {
		t.Run(search, func(t *testing.T) {
			t.Parallel()
			options := domain.ListOptions{
				Search: search,
				Limit:  2,
				Status: "active",
			}
			// Порядок полей и отсутствие маркера повторяют сериализацию до исправления.
			data, err := json.Marshal(struct {
				Kind   domain.CatalogKind
				Parent string
				Search string
				Status string
				Public bool
			}{
				Kind:   domain.CatalogPrograms,
				Parent: parent,
				Search: search,
				Status: options.Status,
				Public: true,
			})
			if err != nil {
				t.Fatal(err)
			}
			digest := sha256.Sum256(data)
			oldScope := base64.RawURLEncoding.EncodeToString(digest[:])
			newScope, err := catalogScope(domain.CatalogPrograms, parent, options, true)
			if err != nil {
				t.Fatal(err)
			}
			affected := strings.ContainsAny(search, `\%_`)
			if (oldScope != newScope) != affected {
				t.Fatal("unrelated cursor compatibility changed", search)
			}
			oldToken, err := encodeCatalogCursor(oldScope, position)
			if err != nil {
				t.Fatal(err)
			}
			calls := 0
			load := func(_ context.Context, gotParent string, got domain.ListOptions) ([]domain.Program, error) {
				calls++
				if gotParent != parent || got.Search != search || got.After == nil || *got.After != position {
					t.Error("request filter or position changed")
				}

				return []domain.Program{}, nil
			}
			key := func(v domain.Program) domain.CatalogPosition {
				return domain.CatalogPosition{
					Name: v.Name,
					ID:   v.ID,
				}
			}
			request := domain.CatalogPageRequest{
				ParentID: parent,
				Options:  options,
				Cursor:   oldToken,
				Public:   true,
			}
			_, err = readCatalogPage(t.Context(), domain.CatalogPrograms, request, load, key)
			if affected {
				var public *apperror.Error
				if !errors.As(err, &public) || public.Status != 400 || calls != 0 {
					t.Fatal("old pattern cursor reached storage", err, calls)
				}
			} else if err != nil || calls != 1 {
				t.Fatal("ordinary old cursor rejected", err, calls)
			}
			request.Cursor, err = encodeCatalogCursor(newScope, position)
			if err != nil {
				t.Fatal(err)
			}
			before := calls
			if _, err = readCatalogPage(t.Context(), domain.CatalogPrograms, request, load, key); err != nil || calls != before+1 {
				t.Fatal("new cursor did not resume", err, calls)
			}
		})
	}
}
