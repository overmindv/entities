package httpapi

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/overmindv/entities/internal/apperror"
	"github.com/overmindv/entities/internal/domain"
	"github.com/overmindv/entities/internal/service"
)

type treeHTTPStore struct {
	service.Store
	topics []domain.Topic
}

func (s treeHTTPStore) ListTopicTree(context.Context, string) ([]domain.Topic, error) {
	return s.topics, nil
}

func (treeHTTPStore) GetCourse(_ context.Context, id string) (domain.Course, error) {
	return domain.Course{
		ID: id,
	}, nil
}

func TestTopicTreeHTTPRejectsPartialResults(t *testing.T) {
	t.Parallel()
	private := "private-parent"
	for _, tc := range []struct {
		name   string
		topics []domain.Topic
		status int
		code   string
	}{
		{
			name:   "overflow",
			topics: make([]domain.Topic, domain.MaxTopicTreeNodes+1),
			status: http.StatusUnprocessableEntity,
			code:   apperror.TopicTreeLimitExceeded,
		},
		{
			name: "orphan",
			topics: []domain.Topic{{
				ID:            "private-child",
				ParentTopicID: &private,
			}},
			status: http.StatusConflict,
			code:   apperror.InvalidTopicTree,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			store := treeHTTPStore{
				topics: tc.topics,
			}
			mux := http.NewServeMux()
			if err := Register(mux, service.New(store), service.New(store), strings.Repeat("a", 32), slog.New(slog.NewTextHandler(io.Discard, nil))); err != nil {
				t.Error(err)

				return
			}
			for _, path := range []string{"/v1/topic-tree", "/v1/courses/" + actorID + "/topic-tree"} {
				res := httptest.NewRecorder()
				mux.ServeHTTP(res, httptest.NewRequest(http.MethodGet, path, nil))
				if res.Code != tc.status || !strings.Contains(res.Body.String(), tc.code) || strings.Contains(res.Body.String(), "private-") {
					t.Errorf("unsafe partial tree response: status=%d", res.Code)
				}
			}
		})
	}
}

func TestTopicTreeBudgetRespectsReadScope(t *testing.T) {
	t.Parallel()
	admin := treeHTTPStore{
		topics: make([]domain.Topic, domain.MaxTopicTreeNodes+1),
	}
	public := treeHTTPStore{
		topics: []domain.Topic{{
			ID: "public-root",
		}},
	}
	token := strings.Repeat("a", 32)
	mux := http.NewServeMux()
	if err := Register(mux, service.New(admin), service.New(public), token, slog.New(slog.NewTextHandler(io.Discard, nil))); err != nil {
		t.Error(err)

		return
	}
	for _, trusted := range []bool{false, true} {
		req := httptest.NewRequest(http.MethodGet, "/v1/topic-tree", nil)
		req.Header.Set("X-User-ID", actorID)
		req.Header.Set("X-User-Roles", "admin")
		if trusted {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		res := httptest.NewRecorder()
		mux.ServeHTTP(res, req)
		if trusted {
			if res.Code != http.StatusUnprocessableEntity {
				t.Errorf("trusted admin did not receive tree limit: %d", res.Code)
			}
		} else if res.Code != http.StatusOK || !strings.Contains(res.Body.String(), "public-root") {
			t.Error("untrusted role selected the admin tree")
		}
	}
}
