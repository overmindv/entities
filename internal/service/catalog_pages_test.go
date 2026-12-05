package service

import (
	"context"
	"encoding/base64"
	"errors"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/overmindv/entities/internal/apperror"
	"github.com/overmindv/entities/internal/domain"
)

func TestCatalogCursorCodec(t *testing.T) {
	t.Parallel()
	options := domain.ListOptions{
		Search: "Линейная",
		Status: "active",
		Limit:  2,
	}
	scope, err := catalogScope(domain.CatalogTopics, "", options, true)
	if err != nil {
		t.Fatal(err)
	}
	position := domain.CatalogPosition{
		Name:       "Повторяющееся имя",
		ID:         uuid.NewString(),
		OrderIndex: -3,
	}
	token, err := encodeCatalogCursor(scope, position)
	if err != nil {
		t.Fatal(err)
	}
	got, err := decodeCatalogCursor(token, scope, domain.CatalogTopics)
	if err != nil || got != position {
		t.Fatal("position did not round-trip", err)
	}
	data, err := base64.RawURLEncoding.DecodeString(token)
	if err != nil {
		t.Fatal(err)
	}
	bad := []string{
		"!", strings.Repeat("a", domain.MaxCatalogCursorBytes+1), token + "=", "\n" + token,
		base64.RawURLEncoding.EncodeToString(append(data, ' ')),
		base64.RawURLEncoding.EncodeToString([]byte(strings.Replace(string(data), `"v":1`, `"v":2`, 1))),
		base64.RawURLEncoding.EncodeToString([]byte(strings.Replace(string(data), `"v":1`, `"v":1,"v":1`, 1))),
		base64.RawURLEncoding.EncodeToString([]byte(strings.Replace(string(data), `"v":1`, `"v":1,"extra":0`, 1))),
	}
	for i, invalid := range bad {
		if _, decodeErr := decodeCatalogCursor(invalid, scope, domain.CatalogTopics); decodeErr == nil {
			t.Error("accepted malformed cursor", i)
		}
	}
	if _, err = decodeCatalogCursor(token, scope+"x", domain.CatalogTopics); err == nil {
		t.Error("accepted a cursor from another query")
	}
	if _, err = decodeCatalogCursor(token, scope, domain.CatalogCourses); err == nil {
		t.Error("accepted topic order for a named catalog")
	}
	position.Name = strings.Repeat("x", domain.MaxCatalogCursorBytes)
	_, err = encodeCatalogCursor(scope, position)
	var appErr *apperror.Error
	if !errors.As(err, &appErr) || appErr.Status != http.StatusUnprocessableEntity {
		t.Error("oversized key must fail without a broken cursor", err)
	}
}

func TestCatalogPageScopeAndSentinel(t *testing.T) {
	t.Parallel()
	request := domain.CatalogPageRequest{
		Options: domain.ListOptions{
			Limit:  2,
			Search: "Name",
			Status: "active",
		},
		ParentID: uuid.NewString(),
		Public:   true,
	}
	items := []domain.University{
		{
			ID:   uuid.NewString(),
			Name: "Name A",
		},
		{
			ID:   uuid.NewString(),
			Name: "Name B",
		},
		{
			ID:   uuid.NewString(),
			Name: "Name C",
		},
	}
	key := func(item domain.University) domain.CatalogPosition {
		return domain.CatalogPosition{
			Name: item.Name,
			ID:   item.ID,
		}
	}
	load := func(_ context.Context, parent string, options domain.ListOptions) ([]domain.University, error) {
		if parent != request.ParentID || !options.CursorPage || options.Limit != 2 || options.After != nil {
			t.Error("invalid first page options")
		}

		return items, nil
	}
	page, err := readCatalogPage(t.Context(), domain.CatalogPrograms, request, load, key)
	if err != nil || !reflect.DeepEqual(page.Items, items[:2]) || page.NextCursor == "" {
		t.Fatal("first page did not trim the sentinel", err)
	}
	request.Cursor = page.NextCursor
	for _, change := range []func(*domain.CatalogPageRequest){
		func(r *domain.CatalogPageRequest) { r.Public = false },
		func(r *domain.CatalogPageRequest) { r.ParentID = uuid.NewString() },
		func(r *domain.CatalogPageRequest) { r.Options.Search = "other" },
		func(r *domain.CatalogPageRequest) { r.Options.Status = "hidden" },
		func(r *domain.CatalogPageRequest) { r.Options.Offset = 1 },
	} {
		changed := request
		change(&changed)
		_, pageErr := readCatalogPage(t.Context(), domain.CatalogPrograms, changed,
			func(context.Context, string, domain.ListOptions) ([]domain.University, error) {
				t.Error("incompatible cursor reached storage")

				return nil, nil
			}, key)
		if pageErr == nil {
			t.Error("accepted incompatible cursor")
		}
	}
	request.Options.Limit = 1
	page, err = readCatalogPage(t.Context(), domain.CatalogPrograms, request,
		func(_ context.Context, _ string, options domain.ListOptions) ([]domain.University, error) {
			if options.After == nil || *options.After != key(items[1]) || options.Limit != 1 {
				t.Error("cursor used sentinel or lost the sort key")
			}

			return nil, nil
		}, key)
	if err != nil || page.Items == nil || len(page.Items) != 0 || page.NextCursor != "" {
		t.Error("empty page must end the traversal", err)
	}
}
