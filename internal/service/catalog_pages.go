package service

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"math"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/overmindv/entities/internal/apperror"
	"github.com/overmindv/entities/internal/domain"
)

type catalogCursor struct {
	Version  int                    `json:"v"`
	Scope    string                 `json:"scope"`
	Position domain.CatalogPosition `json:"position"`
}

func (s *Service) UniversityPage(ctx context.Context, request domain.CatalogPageRequest) (domain.CatalogPage[domain.University], error) {
	return readCatalogPage(ctx, domain.CatalogUniversities, request,
		func(ctx context.Context, _ string, options domain.ListOptions) ([]domain.University, error) {
			return s.store.ListUniversities(ctx, options)
		}, func(item domain.University) domain.CatalogPosition {
			return domain.CatalogPosition{
				Name: item.Name,
				ID:   item.ID,
			}
		})
}

func (s *Service) ProgramPage(ctx context.Context, request domain.CatalogPageRequest) (domain.CatalogPage[domain.Program], error) {
	return readCatalogPage(ctx, domain.CatalogPrograms, request, s.store.ListPrograms,
		func(item domain.Program) domain.CatalogPosition {
			return domain.CatalogPosition{
				Name: item.Name,
				ID:   item.ID,
			}
		})
}

func (s *Service) CoursePage(ctx context.Context, request domain.CatalogPageRequest) (domain.CatalogPage[domain.Course], error) {
	return readCatalogPage(ctx, domain.CatalogCourses, request, s.store.ListCourses,
		func(item domain.Course) domain.CatalogPosition {
			return domain.CatalogPosition{
				Name: item.Name,
				ID:   item.ID,
			}
		})
}

func (s *Service) TopicPage(ctx context.Context, request domain.CatalogPageRequest) (domain.CatalogPage[domain.Topic], error) {
	return readCatalogPage(ctx, domain.CatalogTopics, request, s.store.ListTopics,
		func(item domain.Topic) domain.CatalogPosition {
			return domain.CatalogPosition{
				Name:       item.Title,
				ID:         item.ID,
				OrderIndex: item.OrderIndex,
			}
		})
}

func readCatalogPage[T any](ctx context.Context, kind domain.CatalogKind, request domain.CatalogPageRequest,
	load func(context.Context, string, domain.ListOptions) ([]T, error), key func(T) domain.CatalogPosition,
) (domain.CatalogPage[T], error) {
	options := request.Options
	if options.Offset != 0 || options.After != nil || len(options.Search) > 1024 || !utf8.ValidString(options.Search) || strings.ContainsRune(options.Search, 0) {
		return domain.CatalogPage[T]{}, invalidPage()
	}
	if options.Limit == 0 {
		options.Limit = 50
	}
	if options.Limit < 1 || options.Limit > 200 {
		return domain.CatalogPage[T]{}, invalidPage()
	}
	if options.Status != "" && options.Status != string(domain.StatusActive) && options.Status != string(domain.StatusDraft) &&
		options.Status != string(domain.StatusHidden) && options.Status != string(domain.StatusArchived) {
		return domain.CatalogPage[T]{}, invalidPage()
	}
	parent := strings.TrimSpace(request.ParentID)
	if parent != "" {
		id, err := uuid.Parse(parent)
		if err != nil || len(parent) != 36 || kind == domain.CatalogUniversities {
			return domain.CatalogPage[T]{}, invalidPage()
		}
		parent = id.String()
	}
	scope, err := catalogScope(kind, parent, options, request.Public)
	if err != nil {
		return domain.CatalogPage[T]{}, err
	}
	if request.Cursor != "" {
		position, decodeErr := decodeCatalogCursor(request.Cursor, scope, kind)
		if decodeErr != nil {
			return domain.CatalogPage[T]{}, decodeErr
		}
		options.After = &position
	}
	options.CursorPage = true
	items, err := load(ctx, parent, options)
	if err != nil {
		return domain.CatalogPage[T]{}, err
	}
	if items == nil {
		items = []T{}
	}
	page := domain.CatalogPage[T]{
		Items: items,
	}
	if len(items) > options.Limit {
		page.Items = items[:options.Limit]
		page.NextCursor, err = encodeCatalogCursor(scope, key(page.Items[options.Limit-1]))
	}

	return page, err
}

func catalogScope(kind domain.CatalogKind, parent string, options domain.ListOptions, public bool) (string, error) {
	var searchMode string
	if strings.ContainsAny(options.Search, `\%_`) {
		searchMode = "literal-v1"
	}
	// Пустой SearchMode сохраняет прежний fingerprint обычного поиска.
	data, err := json.Marshal(struct {
		Kind       domain.CatalogKind
		Parent     string
		Search     string
		Status     string
		Public     bool
		SearchMode string `json:",omitempty"`
	}{
		Kind:       kind,
		Parent:     parent,
		Search:     options.Search,
		Status:     options.Status,
		Public:     public,
		SearchMode: searchMode,
	})
	if err != nil {
		return "", err
	}
	hash := sha256.Sum256(data)

	return base64.RawURLEncoding.EncodeToString(hash[:]), nil
}

func encodeCatalogCursor(scope string, position domain.CatalogPosition) (string, error) {
	data, err := json.Marshal(catalogCursor{
		Version:  1,
		Scope:    scope,
		Position: position,
	})
	if err != nil {
		return "", err
	}
	if base64.RawURLEncoding.EncodedLen(len(data)) > domain.MaxCatalogCursorBytes {
		return "", apperror.New(apperror.CatalogCursorKeyTooLarge, "ключ сортировки слишком велик для курсора", http.StatusUnprocessableEntity)
	}

	return base64.RawURLEncoding.EncodeToString(data), nil
}

func decodeCatalogCursor(token, scope string, kind domain.CatalogKind) (domain.CatalogPosition, error) {
	if len(token) > domain.MaxCatalogCursorBytes {
		return domain.CatalogPosition{}, invalidPage()
	}
	data, err := base64.RawURLEncoding.Strict().DecodeString(token)
	if err != nil || base64.RawURLEncoding.EncodeToString(data) != token {
		return domain.CatalogPosition{}, invalidPage()
	}
	var cursor catalogCursor
	if err = json.Unmarshal(data, &cursor); err != nil {
		return domain.CatalogPosition{}, invalidPage()
	}
	canonical, err := json.Marshal(cursor)
	if err != nil || !bytes.Equal(data, canonical) || cursor.Version != 1 || cursor.Scope != scope {
		return domain.CatalogPosition{}, invalidPage()
	}
	position := cursor.Position
	id, err := uuid.Parse(position.ID)
	if err != nil || id == uuid.Nil || id.String() != position.ID || !utf8.ValidString(position.Name) || strings.ContainsRune(position.Name, 0) ||
		position.OrderIndex < math.MinInt32 || position.OrderIndex > math.MaxInt32 || (kind != domain.CatalogTopics && position.OrderIndex != 0) {
		return domain.CatalogPosition{}, invalidPage()
	}

	return position, nil
}

func invalidPage() error {
	return apperror.New(apperror.InvalidCatalogCursor, "некорректный курсор или параметры страницы", http.StatusBadRequest)
}
