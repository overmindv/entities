package domain

const MaxCatalogCursorBytes = 8192

type CatalogKind string

const (
	CatalogUniversities CatalogKind = "universities"
	CatalogPrograms     CatalogKind = "programs"
	CatalogCourses      CatalogKind = "courses"
	CatalogTopics       CatalogKind = "topics"
)

type CatalogPosition struct {
	Name       string `json:"name"`
	ID         string `json:"id"`
	OrderIndex int    `json:"order_index,omitempty"`
}

type CatalogPageRequest struct {
	Options  ListOptions
	ParentID string
	Cursor   string
	Public   bool
}

type CatalogPage[T any] struct {
	Items      []T    `json:"items"`
	NextCursor string `json:"next_cursor"`
}
