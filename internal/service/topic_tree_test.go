package service

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/overmindv/entities/internal/apperror"
	"github.com/overmindv/entities/internal/domain"
)

func TestTopicTreeNodeBudget(t *testing.T) {
	t.Parallel()
	for _, count := range []int{9999, 10000, 10001} {
		t.Run(fmt.Sprint(count), func(t *testing.T) {
			t.Parallel()
			topics := make([]domain.Topic, count)
			for i := range topics {
				topics[i] = domain.Topic{
					ID:         fmt.Sprintf("topic-%d", i),
					OrderIndex: i,
				}
			}
			tree, err := New(treeBenchmarkStore{
				topics: topics,
			}).TopicTree(t.Context(), "")
			if count > domain.MaxTopicTreeNodes {
				assertTreeError(t, tree, err, apperror.TopicTreeLimitExceeded)

				return
			}
			if err != nil || len(tree) != count {
				t.Errorf("incomplete tree: %d nodes, %v", len(tree), err)
			}
		})
	}
}

func TestTopicTreeDepthBudget(t *testing.T) {
	t.Parallel()
	for _, depth := range []int{64, 65, 10000} {
		t.Run(fmt.Sprint(depth), func(t *testing.T) {
			t.Parallel()
			topics := make([]domain.Topic, depth)
			for i := range topics {
				topics[i] = domain.Topic{
					ID: fmt.Sprintf("topic-%d", i),
				}
				if i > 0 {
					topics[i].ParentTopicID = &topics[i-1].ID
				}
			}
			tree, err := BuildTopicTree(topics)
			if depth > domain.MaxTopicTreeDepth {
				assertTreeError(t, tree, err, apperror.TopicTreeLimitExceeded)

				return
			}
			if err != nil || len(tree) != 1 {
				t.Errorf("valid chain rejected: %v", err)
			}
		})
	}
}

func TestTopicTreeRejectsInvalidHierarchy(t *testing.T) {
	t.Parallel()
	first, second := "private-first", "private-second"
	leftCourse, rightCourse := "left-course", "right-course"
	for _, tc := range []struct {
		name   string
		topics []domain.Topic
	}{
		{
			name: "missing parent",
			topics: []domain.Topic{{
				ID:            first,
				ParentTopicID: &second,
			}},
		},
		{
			name: "duplicate",
			topics: []domain.Topic{{
				ID: first,
			}, {
				ID: first,
			}},
		},
		{
			name: "self cycle",
			topics: []domain.Topic{{
				ID:            first,
				ParentTopicID: &first,
			}},
		},
		{
			name: "cycle",
			topics: []domain.Topic{{
				ID:            first,
				ParentTopicID: &second,
			}, {
				ID:            second,
				ParentTopicID: &first,
			}},
		},
		{
			name: "different courses",
			topics: []domain.Topic{{
				ID:       first,
				CourseID: &leftCourse,
			}, {
				ID:            second,
				CourseID:      &rightCourse,
				ParentTopicID: &first,
			}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tree, err := BuildTopicTree(tc.topics)
			assertTreeError(t, tree, err, apperror.InvalidTopicTree)
			if err != nil && (strings.Contains(err.Error(), first) || strings.Contains(err.Error(), second)) {
				t.Error("tree error exposed topic IDs")
			}
		})
	}
}

func TestTopicTreeLateParentAndStableOrder(t *testing.T) {
	t.Parallel()
	parent := "ordered-root"
	topics := []domain.Topic{
		{
			ID:            "second",
			ParentTopicID: &parent,
			OrderIndex:    2,
		},
		{
			ID:            "first",
			ParentTopicID: &parent,
			OrderIndex:    1,
		},
		{
			ID:            "third",
			ParentTopicID: &parent,
			OrderIndex:    2,
		},
		{
			ID: parent,
		},
	}
	tree, err := BuildTopicTree(topics)
	if err != nil || len(tree) != 1 || len(tree[0].Children) != 3 {
		t.Errorf("late parent lost children: %v", err)

		return
	}
	for i, id := range []string{"first", "second", "third"} {
		if tree[0].Children[i].Topic.ID != id {
			t.Error("tree changed stable sibling order")
		}
	}
}

func TestTopicTreeLongCycle(t *testing.T) {
	t.Parallel()
	for _, count := range []int{65, 10000} {
		t.Run(fmt.Sprint(count), func(t *testing.T) {
			t.Parallel()
			topics := make([]domain.Topic, count)
			for i := range topics {
				topics[i].ID = fmt.Sprintf("cycle-%d", i)
				topics[i].ParentTopicID = &topics[(i+1)%count].ID
			}
			tree, err := BuildTopicTree(topics)
			assertTreeError(t, tree, err, apperror.InvalidTopicTree)
		})
	}
}

func TestTopicTreeNestedJSONBudget(t *testing.T) {
	t.Parallel()
	root, child := "nested-root", "nested-child"
	minutes := 90
	topics := []domain.Topic{
		{
			ID:    root,
			Title: "<root>",
		},
		{
			ID:            child,
			ParentTopicID: &root,
			LearningMetadata: &domain.TopicLearningMetadata{
				EstimatedMinutes: &minutes,
				Outcomes:         []string{"first\nsecond", "<third>"},
			},
		},
		{
			ID:            "leaf-a",
			ParentTopicID: &child,
		},
		{
			ID:            "leaf-b",
			ParentTopicID: &child,
		},
		{
			ID:            "sibling",
			ParentTopicID: &root,
		},
		{
			ID: "another-root",
		},
	}
	tree, err := BuildTopicTree(topics)
	if err != nil {
		t.Error(err)

		return
	}
	base, err := json.Marshal(tree)
	if err != nil {
		t.Error(err)

		return
	}
	topics[3].Description = strings.Repeat("x", domain.MaxTopicTreeBytes-len(base)-1)
	tree, err = BuildTopicTree(topics)
	if err != nil {
		t.Errorf("exact nested JSON budget rejected: %v", err)

		return
	}
	payload, err := json.Marshal(tree)
	if err != nil || len(payload)+1 != domain.MaxTopicTreeBytes {
		t.Errorf("nested JSON accounting differs: %d bytes, %v", len(payload)+1, err)
	}
	topics[3].Description += "x"
	tree, err = BuildTopicTree(topics)
	assertTreeError(t, tree, err, apperror.TopicTreeLimitExceeded)
}

func TestTopicTreeExactJSONBudget(t *testing.T) {
	t.Parallel()
	topic := domain.Topic{
		ID: "budget",
	}
	base, err := json.Marshal(topic)
	if err != nil {
		t.Error(err)

		return
	}
	topic.Description = strings.Repeat("x", domain.MaxTopicTreeBytes-3-len(`{"topic":,"children":[]}`)-len(base))
	tree, err := BuildTopicTree([]domain.Topic{topic})
	if err != nil {
		t.Errorf("exact JSON budget rejected: %v", err)

		return
	}
	payload, err := json.Marshal(tree)
	if err != nil || len(payload)+1 != domain.MaxTopicTreeBytes {
		t.Errorf("JSON budget accounting differs: %d bytes, %v", len(payload)+1, err)
	}
	topic.Description += "x"
	tree, err = BuildTopicTree([]domain.Topic{topic})
	assertTreeError(t, tree, err, apperror.TopicTreeLimitExceeded)
	topic.Description = strings.Repeat("\x00", domain.MaxTopicTreeBytes/6)
	tree, err = BuildTopicTree([]domain.Topic{topic})
	assertTreeError(t, tree, err, apperror.TopicTreeLimitExceeded)
}

func assertTreeError(t *testing.T, tree []*domain.TopicTreeNode, err error, code string) {
	t.Helper()
	var appErr *apperror.Error
	if tree != nil || !errors.As(err, &appErr) || appErr.Code != code {
		t.Errorf("expected no tree and %s, got %v", code, err)

		return
	}
	status := http.StatusUnprocessableEntity
	if code == apperror.InvalidTopicTree {
		status = http.StatusConflict
	}
	if appErr.Status != status {
		t.Errorf("unexpected tree error status: %d", appErr.Status)
	}
}
