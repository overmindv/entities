package repository

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"

	"github.com/google/uuid"
	"github.com/overmindv/entities/internal/domain"
)

const (
	topicCreateOperation = "create"
	topicUpdateOperation = "update"
)

func topicJSON(t *testing.T, item domain.Topic) []byte {
	t.Helper()
	body, err := json.Marshal(item)
	if err != nil {
		t.Fatal(err)
	}

	return body
}

//nolint:paralleltest // Проверяет собственную схему до и после миграции.
func TestTopicLongTitleWritesAreAtomic(t *testing.T) {
	f := newTopicTextFixture(t)
	handler := topicHandler(t, New(f.pool))
	for _, migrated := range []bool{false, true} {
		if migrated {
			if err := f.migrate(t.Context(), "../../migrations"); err != nil {
				t.Fatal(err)
			}
		}
		for _, operation := range []string{topicCreateOperation, "publish", topicUpdateOperation} {
			t.Run(fmt.Sprintf("%t/%s", migrated, operation), func(t *testing.T) {
				title := topicWideTitle(t)
				item := domain.Topic{
					Title:  title,
					Slug:   uuid.NewString(),
					Status: domain.StatusActive,
				}
				method, path, status := http.MethodPost, "/v1/topics", http.StatusCreated
				if operation != topicCreateOperation {
					initial := item
					initial.Status = domain.StatusDraft
					if operation == topicUpdateOperation {
						initial.Status, initial.Title = domain.StatusActive, "Short topic"
					}
					created := requireTopic(t, topicRequest(t, handler, cursorActor, "admin", http.MethodPost,
						path, topicJSON(t, initial), http.StatusCreated))
					path += "/" + created.ID
					method, status = http.MethodPut, http.StatusOK
					item.ID = created.ID
					if operation == "publish" {
						method, path = http.MethodPatch, path+"/status"
					}
				}
				before := topicCommittedState(t, f)
				wanted := status
				if !migrated {
					wanted = http.StatusInternalServerError
				}
				response := topicRequest(t, handler, cursorActor, "admin", method, path, topicJSON(t, item), wanted)
				after := topicCommittedState(t, f)
				if !migrated {
					if after != before {
						t.Fatal("failed topic write changed committed rows, versions or outbox")
					}

					return
				}
				written := requireTopic(t, response)
				if written.Title != title || written.Status != domain.StatusActive || written.Slug != item.Slug {
					t.Fatal("long topic write lost title, status or slug")
				}
				rows := before.Rows
				if operation == topicCreateOperation {
					rows++
				}
				if after.Rows != rows || after.Events != before.Events+1 || after.Versions != before.Versions+1 || after.Revision != before.Revision+1 {
					t.Fatal("successful topic write did not produce exactly one business event")
				}
				visible := requireTopic(t, topicRequest(t, handler, cursorActor, "", http.MethodGet,
					"/v1/topics/"+written.ID, nil, http.StatusOK))
				if visible.Title != title {
					t.Fatal("public lookup truncated the long title")
				}
				topicRequest(t, handler, cursorActor, "admin", http.MethodPost, "/v1/topics",
					topicJSON(t, item), http.StatusConflict)
				if topicCommittedState(t, f) != after {
					t.Fatal("conflicting long-title write changed committed business state")
				}
			})
		}
	}
}

//nolint:paralleltest // Использует собственную схему PostgreSQL.
func TestTopicGeneratedSlugKeepsLongTitle(t *testing.T) {
	f := newTopicTextFixture(t)
	handler := topicHandler(t, New(f.pool))
	title := topicWideTitle(t)
	body := topicJSON(t, domain.Topic{
		Title:  title,
		Status: domain.StatusDraft,
	})
	created := requireTopic(t, topicRequest(t, handler, cursorActor, "admin", http.MethodPost,
		"/v1/topics", body, http.StatusCreated))
	if created.Title != title || created.Slug == "" || len(created.Slug) > 1024 {
		t.Fatal("generated slug must fit an index without truncating the title")
	}
	if err := f.migrate(t.Context(), "../../migrations"); err != nil {
		t.Fatal(err)
	}
	published := requireTopic(t, topicRequest(t, handler, cursorActor, "admin", http.MethodPatch,
		"/v1/topics/"+created.ID+"/status", topicJSON(t, domain.Topic{
			Status: domain.StatusActive,
		}), http.StatusOK))
	if published.Title != title || published.Slug != created.Slug {
		t.Fatal("publishing changed generated slug or title")
	}
	updatedTitle := topicWideTitle(t)
	updated := requireTopic(t, topicRequest(t, handler, cursorActor, "admin", http.MethodPut,
		"/v1/topics/"+created.ID, topicJSON(t, domain.Topic{
			Title: updatedTitle,
		}), http.StatusOK))
	if updated.Title != updatedTitle || updated.Slug == created.Slug || len(updated.Slug) > 1024 {
		t.Fatal("active topic update lost title or generated an unsafe slug")
	}
}
