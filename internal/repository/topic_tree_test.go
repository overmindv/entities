package repository

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/overmindv/entities/internal/apperror"
	"github.com/overmindv/entities/internal/domain"
	"github.com/overmindv/entities/internal/service"
)

//nolint:paralleltest // Проверяется общий лес в выделенной component-БД.
func TestTopicTreeRepositoryNodeBudget(t *testing.T) {
	store, course, actor := treeCourseFixture(t)
	if course.ID == "" {
		return
	}
	ctx := t.Context()
	root, createErr := store.CreateTopic(ctx, domain.Topic{
		CourseID:   &course.ID,
		Title:      "late root",
		Slug:       uuid.NewString(),
		OrderIndex: domain.MaxTopicTreeNodes + 2,
		Difficulty: "basic",
		Status:     domain.StatusActive,
		CreatedBy:  actor,
	})
	if createErr != nil {
		t.Error(createErr)

		return
	}
	add := func(first, last int) bool {
		t.Helper()
		_, err := store.pool.Exec(ctx, `INSERT INTO topics
            (course_id,parent_topic_id,title,slug,order_index,difficulty,status,created_by,updated_by)
            SELECT $1,$2,'tree topic '||n,'tree-'||n,n,'basic','active',$3,$3
            FROM generate_series($4::int,$5::int) n`, course.ID, root.ID, actor, first, last)
		if err != nil {
			t.Error(err)

			return false
		}

		return true
	}
	if !add(1, 9998) {
		return
	}
	for _, count := range []int{9999, 10000, 10001} {
		if count > 9999 && !add(count-1, count-1) {
			return
		}
		for _, reader := range []*Postgres{store, store.PublicReads()} {
			tree, err := service.New(reader).TopicTree(ctx, course.ID)
			if count > domain.MaxTopicTreeNodes {
				assertTreeRepositoryError(t, err, apperror.TopicTreeLimitExceeded)
				if tree != nil {
					t.Error("overflow returned a partial tree")
				}

				continue
			}
			if err != nil || len(tree) != 1 || tree[0].Topic.ID != root.ID || len(tree[0].Children) != count-1 {
				t.Errorf("incomplete %d-node tree: %v", count, err)
			}
		}
	}
	for _, reader := range []*Postgres{store, store.PublicReads()} {
		rows, err := reader.ListTopicTree(ctx, "")
		assertTreeRepositoryError(t, err, apperror.TopicTreeLimitExceeded)
		if rows != nil {
			t.Error("global forest overflow returned rows")
		}
		page, err := reader.ListTopics(ctx, course.ID, domain.ListOptions{
			Limit: 200,
		})
		if err != nil || len(page) != 200 {
			t.Errorf("pagination stopped working after tree overflow: %v", err)
		}
	}
	if _, err := store.ChangeTopicStatus(ctx, root.ID, domain.StatusHidden, actor); err != nil {
		t.Error(err)

		return
	}
	tree, err := service.New(store.PublicReads()).TopicTree(ctx, course.ID)
	if err != nil || len(tree) != 0 {
		t.Errorf("hidden branch changed public tree or disclosed overflow: %v", err)
	}
}

//nolint:paralleltest // Тест меняет собственные строки общей component-БД.
func TestTopicTreeRepositoryReadBytes(t *testing.T) {
	store, course, actor := treeCourseFixture(t)
	if course.ID == "" {
		return
	}
	_, err := store.pool.Exec(t.Context(), `INSERT INTO topics
        (course_id,title,slug,description,difficulty,status,created_by,updated_by)
        SELECT $1,'large topic '||n,'large-'||n,$2,'basic','active',$3,$3
        FROM generate_series(1,9) n`, course.ID, strings.Repeat("x", 1<<20), actor)
	if err != nil {
		t.Error(err)

		return
	}
	for _, reader := range []*Postgres{store, store.PublicReads()} {
		rows, err := reader.ListTopicTree(t.Context(), course.ID)
		assertTreeRepositoryError(t, err, apperror.TopicTreeLimitExceeded)
		if rows != nil {
			t.Error("byte overflow retained partial rows")
		}
		if err := reader.Ping(t.Context()); err != nil {
			t.Errorf("canceled tree query left unusable pool: %v", err)
		}
	}
}

//nolint:paralleltest // Проверяется видимость после удаления родителя в component-БД.
func TestTopicTreeRepositoryMissingParent(t *testing.T) {
	store, course, actor := treeCourseFixture(t)
	if course.ID == "" {
		return
	}
	root, err := store.CreateTopic(t.Context(), domain.Topic{
		CourseID:   &course.ID,
		Title:      "parent",
		Slug:       uuid.NewString(),
		Difficulty: "basic",
		Status:     domain.StatusActive,
		CreatedBy:  actor,
	})
	if err != nil {
		t.Error(err)

		return
	}
	_, err = store.CreateTopic(t.Context(), domain.Topic{
		CourseID:      &course.ID,
		ParentTopicID: &root.ID,
		Title:         "child",
		Slug:          uuid.NewString(),
		Difficulty:    "basic",
		Status:        domain.StatusActive,
		CreatedBy:     actor,
	})
	if err != nil {
		t.Error(err)

		return
	}
	if deleteErr := store.DeleteTopic(t.Context(), root.ID, actor); deleteErr != nil {
		t.Error(deleteErr)

		return
	}
	tree, err := service.New(store).TopicTree(t.Context(), course.ID)
	assertTreeRepositoryError(t, err, apperror.InvalidTopicTree)
	if tree != nil {
		t.Error("missing parent became a root")
	}
	tree, err = service.New(store.PublicReads()).TopicTree(t.Context(), course.ID)
	if err != nil || len(tree) != 0 {
		t.Errorf("deleted parent exposed a public child: %v", err)
	}
}

//nolint:paralleltest // Проверяется ограниченный обход в общей component-БД.
func TestTopicTreeRepositoryDepthBudget(t *testing.T) {
	store, course, actor := treeCourseFixture(t)
	if course.ID == "" {
		return
	}
	// Последние уровни не должны скрываться за ограничением рекурсивного SQL.
	_, insertErr := store.pool.Exec(t.Context(), `INSERT INTO topics
        (id,course_id,parent_topic_id,title,slug,difficulty,status,created_by,updated_by)
        SELECT md5($1::text||n)::uuid,$1::uuid,
            CASE WHEN n=1 THEN NULL ELSE md5($1::text||(n-1))::uuid END,
            'deep topic '||n,'deep-'||n,'basic','active',$2,$2
        FROM generate_series(1,1000) n`, course.ID, actor)
	if insertErr != nil {
		t.Error(insertErr)

		return
	}
	for _, reader := range []*Postgres{store, store.PublicReads()} {
		tree, err := service.New(reader).TopicTree(t.Context(), course.ID)
		assertTreeRepositoryError(t, err, apperror.TopicTreeLimitExceeded)
		if tree != nil {
			t.Error("deep tree returned a truncated success")
		}
	}
	rows, err := store.PublicReads().ListTopicTree(t.Context(), course.ID)
	if err != nil || len(rows) != domain.MaxTopicTreeDepth+1 {
		t.Errorf("public query did not retain the depth sentinel: %d rows, %v", len(rows), err)
	}
}

//nolint:paralleltest // Глобальная выборка сверяется с public view в component-БД.
func TestTopicTreeRepositoryPublicParity(t *testing.T) {
	store, course, actor := treeCourseFixture(t)
	if course.ID == "" {
		return
	}
	ids := make([]string, 9)
	for i := range ids {
		ids[i] = uuid.NewString()
	}
	items := []domain.Topic{
		{
			ID:       ids[0],
			CourseID: &course.ID,
		},
		{
			ID:            ids[1],
			CourseID:      &course.ID,
			ParentTopicID: &ids[0],
		},
		{
			ID:       ids[2],
			CourseID: &course.ID,
			Status:   domain.StatusHidden,
		},
		{
			ID:            ids[3],
			CourseID:      &course.ID,
			ParentTopicID: &ids[2],
		},
		{
			ID: ids[4],
		},
		{
			ID:            ids[5],
			ParentTopicID: &ids[4],
		},
		{
			ID:            ids[6],
			CourseID:      &course.ID,
			ParentTopicID: &ids[4],
		},
		{
			ID:       ids[7],
			CourseID: &course.ID,
		},
		{
			ID:            ids[8],
			CourseID:      &course.ID,
			ParentTopicID: &ids[7],
		},
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if _, err := store.pool.Exec(ctx, "DELETE FROM topics WHERE id=ANY($1::uuid[])", ids); err != nil {
			t.Errorf("cleanup own parity topics: %v", err)
		}
	})
	for _, item := range items {
		item.Title, item.Slug = item.ID, item.ID
		item.Difficulty, item.CreatedBy = "basic", actor
		if item.Status == "" {
			item.Status = domain.StatusActive
		}
		// Явные ID позволяют проверить поврежденные связи в обход service validation.
		if _, err := store.pool.Exec(t.Context(), `INSERT INTO topics
            (id,course_id,parent_topic_id,title,slug,difficulty,status,created_by,updated_by)
            VALUES ($1,$2,$3,$4,$4,$5,$6,$7,$7)`,
			item.ID, item.CourseID, item.ParentTopicID, item.Title, item.Difficulty, item.Status, actor); err != nil {
			t.Error(err)

			return
		}
	}
	if _, err := store.pool.Exec(t.Context(), "UPDATE topics SET parent_topic_id=$1 WHERE id=$2", ids[8], ids[7]); err != nil {
		t.Error(err)

		return
	}
	compare := func() {
		t.Helper()
		public := store.PublicReads()
		want, listErr := public.ListTopics(t.Context(), "", domain.ListOptions{
			Limit: domain.MaxTopicTreeNodes + 1,
		})
		got, treeErr := public.ListTopicTree(t.Context(), "")
		if listErr != nil || treeErr != nil || len(got) != len(want) {
			t.Errorf("global tree differs from public view: %d/%d, %v, %v", len(got), len(want), treeErr, listErr)

			return
		}
		for i := range want {
			if got[i].ID != want[i].ID {
				t.Error("global tree visibility or order differs from public view")
			}
		}
	}
	compare()
	if _, err := store.ChangeCourseStatus(t.Context(), course.ID, domain.StatusHidden, actor); err != nil {
		t.Error(err)

		return
	}
	compare()
}

func treeCourseFixture(t *testing.T) (*Postgres, domain.Course, string) {
	t.Helper()
	store := New(testCatalogPool(t, ""))
	actor := uuid.NewString()
	course, err := store.CreateCourse(t.Context(), domain.Course{
		Name:      "tree fixture",
		Slug:      uuid.NewString(),
		Status:    domain.StatusActive,
		CreatedBy: actor,
	})
	if err != nil {
		t.Error(err)

		return store, domain.Course{}, actor
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if _, err := store.pool.Exec(ctx, "DELETE FROM topics WHERE course_id=$1", course.ID); err != nil {
			t.Errorf("cleanup own tree topics: %v", err)
		}
		if err := store.DeleteCourse(ctx, course.ID, actor); err != nil {
			t.Errorf("cleanup own tree course: %v", err)
		}
	})

	return store, course, actor
}

func assertTreeRepositoryError(t *testing.T, err error, code string) {
	t.Helper()
	var appErr *apperror.Error
	if !errors.As(err, &appErr) || appErr.Code != code {
		t.Errorf("expected %s, got %v", code, err)
	}
}
