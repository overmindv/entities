package httpapi

import (
	"net/http"
	"net/url"
	"strconv"

	"github.com/overmindv/entities/internal/apperror"
	"github.com/overmindv/entities/internal/domain"
)

func (h *Handler) cursorRequest(r *http.Request, parentKey string) (domain.CatalogPageRequest, bool, error) {
	values, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return domain.CatalogPageRequest{}, false, badPageQuery()
	}
	if !values.Has("cursor") {
		return domain.CatalogPageRequest{}, false, nil
	}
	for _, key := range []string{"cursor", limitParam, "search", "status", parentKey} {
		if len(values[key]) > 1 {
			return domain.CatalogPageRequest{}, true, badPageQuery()
		}
	}
	if values.Has("offset") {
		return domain.CatalogPageRequest{}, true, badPageQuery()
	}
	limit := 50
	if values.Has(limitParam) {
		limit, err = strconv.Atoi(values.Get(limitParam))
		if err != nil || limit < 1 || limit > 200 {
			return domain.CatalogPageRequest{}, true, badPageQuery()
		}
	}
	_, admin := h.gatewayAdmin(r)

	return domain.CatalogPageRequest{
		Options: domain.ListOptions{
			Search: values.Get("search"),
			Status: values.Get("status"),
			Limit:  limit,
		},
		ParentID: values.Get(parentKey),
		Cursor:   values.Get("cursor"),
		Public:   !admin,
	}, true, nil
}

func badPageQuery() error {
	return apperror.New(apperror.InvalidCatalogCursor, "некорректный курсор или параметры страницы", http.StatusBadRequest)
}
