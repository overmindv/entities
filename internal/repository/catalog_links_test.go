package repository

import (
	"testing"

	"github.com/google/uuid"
	"github.com/overmindv/entities/internal/domain"
)

func TestCatalogLinksCanBeAttachedAndCleared(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	store := New(testCatalogPool(t, ""))
	actor := uuid.NewString()
	u, err := store.CreateUniversity(ctx, domain.University{
		Name:      actor,
		Status:    domain.StatusActive,
		CreatedBy: actor,
	})
	if err != nil {
		t.Fatal(err)
	}
	p, err := store.CreateProgram(ctx, domain.Program{
		Name:        actor,
		DegreeLevel: "other",
		Status:      domain.StatusActive,
		CreatedBy:   actor,
		UpdatedBy:   actor,
	})
	if err != nil {
		t.Fatal(err)
	}
	c, err := store.CreateCourse(ctx, domain.Course{
		Name:      actor,
		Slug:      actor,
		Status:    domain.StatusActive,
		CreatedBy: actor,
		UpdatedBy: actor,
	})
	if err != nil {
		t.Fatal(err)
	}
	root, err := store.CreateTopic(ctx, domain.Topic{
		Title:      actor,
		Slug:       actor,
		Difficulty: "basic",
		Status:     domain.StatusActive,
		CreatedBy:  actor,
		CourseID:   &c.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	child, err := store.CreateTopic(ctx, domain.Topic{
		Title:      actor,
		Slug:       uuid.NewString(),
		Difficulty: "basic",
		Status:     domain.StatusActive,
		CreatedBy:  actor,
		UpdatedBy:  actor,
	})
	if err != nil {
		t.Fatal(err)
	}

	p.UniversityID = &u.ID
	if saved, updateErr := store.UpdateProgram(ctx, p); updateErr != nil || !sameOptionalString(saved.UniversityID, &u.ID) {
		t.Fatalf("program link not saved: %v, %v", saved.UniversityID, updateErr)
	}
	c.ProgramID = &p.ID
	if saved, updateErr := store.UpdateCourse(ctx, c); updateErr != nil || !sameOptionalString(saved.ProgramID, &p.ID) {
		t.Fatalf("course link not saved: %v, %v", saved.ProgramID, updateErr)
	}
	child.CourseID, child.ParentTopicID = &c.ID, &root.ID
	if saved, updateErr := store.UpdateTopic(ctx, child); updateErr != nil ||
		!sameOptionalString(saved.CourseID, &c.ID) || !sameOptionalString(saved.ParentTopicID, &root.ID) {
		t.Fatalf("topic links not saved: %+v, %v", saved, updateErr)
	}
	// Изменение без переданных полей привязки оставляет связи как в базе.
	rename := child
	rename.CourseID, rename.ParentTopicID = nil, nil
	rename.KeepCourseID, rename.KeepParentTopicID = true, true
	rename.Title = "Новое название"
	if saved, updateErr := store.UpdateTopic(ctx, rename); updateErr != nil ||
		!sameOptionalString(saved.CourseID, &c.ID) || !sameOptionalString(saved.ParentTopicID, &root.ID) {
		t.Fatalf("переименование изменило привязку темы: %+v, %v", saved, updateErr)
	}
	root.CourseID = nil
	if _, err := store.UpdateTopic(ctx, root); err == nil {
		t.Fatal("moving a topic with children must be rejected")
	}
	child.CourseID, child.ParentTopicID = nil, nil
	if saved, updateErr := store.UpdateTopic(ctx, child); updateErr != nil || saved.CourseID != nil || saved.ParentTopicID != nil {
		t.Fatalf("topic links not cleared: %+v, %v", saved, updateErr)
	}
	c.ProgramID = nil
	if saved, updateErr := store.UpdateCourse(ctx, c); updateErr != nil || saved.ProgramID != nil {
		t.Fatalf("course link not cleared: %+v, %v", saved, updateErr)
	}
	p.UniversityID = nil
	if saved, updateErr := store.UpdateProgram(ctx, p); updateErr != nil || saved.UniversityID != nil {
		t.Fatalf("program link not cleared: %+v, %v", saved, updateErr)
	}
}
