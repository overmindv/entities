package repository

import (
	"context"
	"errors"
	"strings"

	pg "github.com/go-jet/jet/v2/postgres"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	db "github.com/overmindv/entities/internal/adapter/postgres"
	"github.com/overmindv/entities/internal/adapter/postgres/generated/enum"
	"github.com/overmindv/entities/internal/adapter/postgres/generated/table"
	"github.com/overmindv/entities/internal/adapter/postgres/generated/view"
	"github.com/overmindv/entities/internal/apperror"
	"github.com/overmindv/entities/internal/domain"
	"github.com/samber/lo"
)

// Postgres реализует storage contract Entities поверх PostgreSQL.
type Postgres struct {
	pool        *pgxpool.Pool
	publicReads bool
}

// New создаёт PostgreSQL repository с готовым pgx pool.
func New(pool *pgxpool.Pool) *Postgres {
	return &Postgres{
		pool: pool,
	}
}

func (r *Postgres) PublicReads() *Postgres {
	return &Postgres{
		pool:        r.pool,
		publicReads: true,
	}
}

var (
	universities  = table.Universities.FromSchema("")
	programs      = table.Programs.FromSchema("")
	courses       = table.Courses.FromSchema("")
	topics        = table.Topics.FromSchema("")
	prerequisites = table.TopicPrerequisites.FromSchema("")

	// Представления повторяют колонки каталога. Общий псевдоним сохраняет порядок Scan.
	publicUniversities = view.CatalogPublicUniversities.FromSchema("").AS(universities.TableName())
	publicPrograms     = view.CatalogPublicPrograms.FromSchema("").AS(programs.TableName())
	publicCourses      = view.CatalogPublicCourses.FromSchema("").AS(courses.TableName())
	publicTopics       = view.CatalogPublicTopics.FromSchema("").AS(topics.TableName())
)

const aggregateUniversity = "university"

var catalogSearchEscaper = strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)

func (r *Postgres) catalogRead(base, public pg.Table) pg.Table {
	if r.publicReads {
		return public
	}

	return base
}

func catalogFilter(deleted pg.ColumnTimestampz, status, name pg.ColumnString, options domain.ListOptions) pg.BoolExpression {
	condition := deleted.IS_NULL()
	if options.Status != "" {
		condition = condition.AND(pg.CAST(status).AS_TEXT().EQ(pg.Text(options.Status)))
	}
	if options.Search != "" {
		condition = condition.AND(catalogSearch(name, options.Search))
	}

	return condition
}

func catalogSearch(column pg.ColumnString, search string) pg.BoolExpression {
	return pg.BoolExp(pg.BinaryOperator(column, pg.Text(catalogSearchPattern(search)), "ILIKE"))
}

func catalogSearchPattern(search string) string {
	if strings.ContainsAny(search, `\%_`) {
		search = catalogSearchEscaper.Replace(search)
	}

	return "%" + search + "%"
}

func catalogPage(query pg.SelectStatement, options domain.ListOptions) pg.SelectStatement {
	return query.OFFSET(int64(options.Offset)).FETCH_FIRST(pg.Int(int64(options.Limit))).ROWS_ONLY()
}

func universityColumns(t *table.UniversitiesTable) pg.ColumnList {
	return pg.ColumnList{t.ID, t.Name, t.ShortName, t.City, t.Country, t.WebsiteURL, t.LogoFileID, t.Status,
		t.CreatedBy, t.UpdatedBy, t.CreatedAt, t.UpdatedAt, t.DeletedAt}
}

func programColumns(t *table.ProgramsTable) pg.ColumnList {
	return pg.ColumnList{t.ID, t.UniversityID, t.Name, t.ShortName, t.Faculty, t.DegreeLevel, t.StartYear, t.Status,
		t.CreatedBy, t.UpdatedBy, t.CreatedAt, t.UpdatedAt, t.DeletedAt}
}

func courseColumns(t *table.CoursesTable) pg.ColumnList {
	return pg.ColumnList{t.ID, t.ProgramID, t.Name, t.Slug, t.Description, t.Semester, t.YearNumber, t.Status,
		t.CreatedBy, t.UpdatedBy, t.CreatedAt, t.UpdatedAt, t.DeletedAt}
}

func topicColumns(t *table.TopicsTable) pg.ColumnList {
	return pg.ColumnList{t.ID, t.CourseID, t.ParentTopicID, t.Title, t.Slug, t.Description, t.OrderIndex,
		t.Difficulty, t.Status, t.CreatedBy, t.UpdatedBy, t.CreatedAt, t.UpdatedAt, t.DeletedAt,
		t.EstimatedStudyMinutes, t.LearningOutcomes}
}

// Ping проверяет доступность PostgreSQL.
func (r *Postgres) Ping(ctx context.Context) error {
	return r.pool.Ping(ctx)
}

// CreateUniversity создаёт университет и outbox event.
func (r *Postgres) CreateUniversity(ctx context.Context, item domain.University) (domain.University, error) {
	return writeCatalog(ctx, r.pool, func(tx pgx.Tx) (domain.University, error) {
		t := universities
		statement := t.INSERT(t.Name, t.ShortName, t.City, t.Country, t.WebsiteURL, t.LogoFileID, t.Status, t.CreatedBy, t.UpdatedBy).
			VALUES(item.Name, item.ShortName, item.City, item.Country, item.WebsiteURL, item.LogoFileID,
				item.Status, item.CreatedBy, item.CreatedBy).
			RETURNING(universityColumns(t))
		row := db.QueryRow(ctx, tx, statement)
		result, err := scanUniversity(row)
		if err != nil {
			return domain.University{}, translateConstraint(err, apperror.UniversityAlreadyExists)
		}
		if result.LogoFileID != nil {
			if err := putLogoBinding(ctx, tx, result.ID, result.LogoFileID, item.CreatedBy); err != nil {
				return domain.University{}, err
			}
		}

		return result, insertCatalogEvent(ctx, tx, "catalog.university.created", aggregateUniversity, result.ID, item.CreatedBy, result)
	})
}

// GetUniversity возвращает активный университет по ID.
func (r *Postgres) GetUniversity(ctx context.Context, id string) (domain.University, error) {
	t := universities
	statement := r.catalogRead(t, publicUniversities).SELECT(universityColumns(t)).
		WHERE(t.ID.EQ(db.UUID(id)).AND(t.DeletedAt.IS_NULL()))
	row := db.QueryRow(ctx, r.pool, statement)
	item, err := scanUniversity(row)

	return item, translateNotFound(err, apperror.UniversityNotFound)
}

func (r *Postgres) UniversityLogoFile(ctx context.Context, id string) (*string, error) {
	var fileID *string
	t := universities
	statement := t.SELECT(pg.CAST(t.LogoFileID).AS_TEXT()).WHERE(t.ID.EQ(db.UUID(id)).AND(t.DeletedAt.IS_NULL()))
	err := db.QueryRow(ctx, r.pool, statement).Scan(&fileID)

	return fileID, translateNotFound(err, apperror.UniversityNotFound)
}

// ListUniversities возвращает активные университеты с фильтрацией через Jet query builder.
func (r *Postgres) ListUniversities(ctx context.Context, options domain.ListOptions) ([]domain.University, error) {
	rows, err := db.Query(ctx, r.pool, r.universityPage(options))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := make([]domain.University, 0)
	for rows.Next() {
		item, scanErr := scanUniversity(rows)
		if scanErr != nil {
			return nil, scanErr
		}
		result = append(result, item)
	}

	return result, rows.Err()
}

// UpdateUniversity обновляет университет и пишет outbox event.
func (r *Postgres) UpdateUniversity(ctx context.Context, item domain.University, expectedLogo *string) (domain.University, error) {
	return writeCatalog(ctx, r.pool, func(tx pgx.Tx) (domain.University, error) {
		t := universities
		current := t.ID.EQ(db.UUID(item.ID)).AND(t.DeletedAt.IS_NULL())
		logoMatches := pg.BoolExp(pg.BinaryOperator(t.LogoFileID, db.UUID(expectedLogo), "IS NOT DISTINCT FROM"))
		statement := t.UPDATE(t.Name, t.ShortName, t.City, t.Country, t.WebsiteURL, t.LogoFileID, t.UpdatedBy, t.UpdatedAt).
			SET(item.Name, item.ShortName, item.City, item.Country, item.WebsiteURL, item.LogoFileID, item.UpdatedBy, pg.NOW()).
			WHERE(current.AND(logoMatches)).
			RETURNING(universityColumns(t))
		row := db.QueryRow(ctx, tx, statement)
		result, err := scanUniversity(row)
		if errors.Is(err, pgx.ErrNoRows) {
			var exists bool
			check := pg.SELECT(pg.EXISTS(t.SELECT(pg.Int32(1)).WHERE(current)))
			if readErr := db.QueryRow(ctx, tx, check).Scan(&exists); readErr != nil {
				return domain.University{}, readErr
			}
			if exists {
				return domain.University{}, apperror.New(apperror.UniversityLogoChanged, "логотип уже изменен", 409)
			}
		}
		if err != nil {
			return domain.University{}, translateConstraint(translateNotFound(err, apperror.UniversityNotFound), apperror.UniversityAlreadyExists)
		}
		if lo.FromPtr(expectedLogo) != lo.FromPtr(result.LogoFileID) {
			if err := putLogoBinding(ctx, tx, result.ID, result.LogoFileID, item.UpdatedBy); err != nil {
				return domain.University{}, err
			}
		}

		return result, insertCatalogEvent(ctx, tx, "catalog.university.updated", aggregateUniversity, result.ID, item.UpdatedBy, result)
	})
}

// DeleteUniversity выполняет soft delete университета.
func (r *Postgres) DeleteUniversity(ctx context.Context, id, actorID string) error {
	t := universities
	statement := catalogDelete(t, t.ID, t.UpdatedBy, t.UpdatedAt, t.DeletedAt, id, actorID)

	return r.softDelete(ctx, statement, aggregateUniversity, apperror.UniversityNotFound, id, actorID)
}

// ChangeUniversityStatus меняет status университета и пишет outbox event.
func (r *Postgres) ChangeUniversityStatus(ctx context.Context, id string, status domain.Status, actorID string) (domain.University, error) {
	return writeCatalog(ctx, r.pool, func(tx pgx.Tx) (domain.University, error) {
		t := universities
		statement := t.UPDATE(t.Status, t.UpdatedBy, t.UpdatedAt).SET(status, actorID, pg.NOW()).
			WHERE(t.ID.EQ(db.UUID(id)).AND(t.DeletedAt.IS_NULL())).
			RETURNING(universityColumns(t))
		row := db.QueryRow(ctx, tx, statement)
		result, err := scanUniversity(row)
		if err != nil {
			return domain.University{}, translateConstraint(translateNotFound(err, apperror.UniversityNotFound), apperror.UniversityAlreadyExists)
		}

		return result, insertCatalogEvent(ctx, tx, "catalog.university.updated", aggregateUniversity, id, actorID, result)
	})
}

// CreateProgram создаёт программу, если parent university существует или не задан.
func (r *Postgres) CreateProgram(ctx context.Context, item domain.Program) (domain.Program, error) {
	if item.UniversityID != nil {
		exists, err := r.activeUniversityExists(ctx, *item.UniversityID)
		if err != nil {
			return domain.Program{}, err
		}
		if !exists {
			return domain.Program{}, apperror.New(apperror.UniversityNotFound, "университет не найден", 404)
		}
	}

	return writeCatalog(ctx, r.pool, func(tx pgx.Tx) (domain.Program, error) {
		t := programs
		statement := t.INSERT(t.UniversityID, t.Name, t.ShortName, t.Faculty, t.DegreeLevel, t.StartYear, t.Status, t.CreatedBy, t.UpdatedBy).
			VALUES(item.UniversityID, item.Name, item.ShortName, item.Faculty, item.DegreeLevel, item.StartYear, item.Status, item.CreatedBy, item.CreatedBy).
			RETURNING(programColumns(t))
		row := db.QueryRow(ctx, tx, statement)
		result, err := scanProgram(row)
		if err != nil {
			return domain.Program{}, translateConstraint(err, apperror.ProgramAlreadyExists)
		}

		return result, insertCatalogEvent(ctx, tx, "catalog.program.created", "program", result.ID, item.CreatedBy, result)
	})
}

// GetProgram возвращает активную программу по ID.
func (r *Postgres) GetProgram(ctx context.Context, id string) (domain.Program, error) {
	t := programs
	statement := r.catalogRead(t, publicPrograms).SELECT(programColumns(t)).
		WHERE(t.ID.EQ(db.UUID(id)).AND(t.DeletedAt.IS_NULL()))
	item, err := scanProgram(db.QueryRow(ctx, r.pool, statement))

	return item, translateNotFound(err, apperror.ProgramNotFound)
}

// ListPrograms возвращает активные программы parent university или общий список.
func (r *Postgres) ListPrograms(ctx context.Context, parentID string, options domain.ListOptions) ([]domain.Program, error) {
	rows, err := db.Query(ctx, r.pool, r.programPage(parentID, options))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := make([]domain.Program, 0)
	for rows.Next() {
		item, scanErr := scanProgram(rows)
		if scanErr != nil {
			return nil, scanErr
		}
		result = append(result, item)
	}

	return result, rows.Err()
}

// UpdateProgram обновляет программу и пишет outbox event.
func (r *Postgres) UpdateProgram(ctx context.Context, item domain.Program) (domain.Program, error) {
	return writeCatalog(ctx, r.pool, func(tx pgx.Tx) (domain.Program, error) {
		t := programs
		current := t.ID.EQ(db.UUID(item.ID)).AND(t.DeletedAt.IS_NULL())
		var oldParent *string
		if err := db.QueryRow(ctx, tx, t.SELECT(t.UniversityID).WHERE(current).FOR(pg.UPDATE())).Scan(&oldParent); err != nil {
			return domain.Program{}, translateNotFound(err, apperror.ProgramNotFound)
		}
		if item.KeepUniversityID {
			item.UniversityID = oldParent
		}
		moved := !sameOptionalString(oldParent, item.UniversityID)
		if moved && item.UniversityID != nil {
			parent := universities
			var id string
			query := parent.SELECT(parent.ID).WHERE(parent.ID.EQ(db.UUID(item.UniversityID)).AND(parent.DeletedAt.IS_NULL())).FOR(pg.SHARE())
			if err := db.QueryRow(ctx, tx, query).Scan(&id); err != nil {
				return domain.Program{}, translateNotFound(err, apperror.UniversityNotFound)
			}
		}
		statement := t.UPDATE(t.UniversityID, t.Name, t.ShortName, t.Faculty, t.DegreeLevel, t.StartYear, t.UpdatedBy, t.UpdatedAt).
			SET(item.UniversityID, item.Name, item.ShortName, item.Faculty, item.DegreeLevel, item.StartYear, item.UpdatedBy, pg.NOW()).
			WHERE(current).
			RETURNING(programColumns(t))
		result, err := scanProgram(db.QueryRow(ctx, tx, statement))
		if err != nil {
			return domain.Program{}, translateConstraint(translateNotFound(err, apperror.ProgramNotFound), apperror.ProgramAlreadyExists)
		}

		return result, insertCatalogEventWithReset(ctx, tx, "catalog.program.updated", "program", result.ID, item.UpdatedBy, result, moved)
	})
}

// DeleteProgram выполняет soft delete программы.
func (r *Postgres) DeleteProgram(ctx context.Context, id, actorID string) error {
	t := programs
	statement := catalogDelete(t, t.ID, t.UpdatedBy, t.UpdatedAt, t.DeletedAt, id, actorID)

	return r.softDelete(ctx, statement, "program", apperror.ProgramNotFound, id, actorID)
}

// ChangeProgramStatus меняет status программы и пишет outbox event.
func (r *Postgres) ChangeProgramStatus(ctx context.Context, id string, status domain.Status, actorID string) (domain.Program, error) {
	return writeCatalog(ctx, r.pool, func(tx pgx.Tx) (domain.Program, error) {
		t := programs
		statement := t.UPDATE(t.Status, t.UpdatedBy, t.UpdatedAt).SET(status, actorID, pg.NOW()).
			WHERE(t.ID.EQ(db.UUID(id)).AND(t.DeletedAt.IS_NULL())).
			RETURNING(programColumns(t))
		result, err := scanProgram(db.QueryRow(ctx, tx, statement))
		if err != nil {
			return domain.Program{}, translateConstraint(translateNotFound(err, apperror.ProgramNotFound), apperror.ProgramAlreadyExists)
		}

		return result, insertCatalogEvent(ctx, tx, "catalog.program.updated", "program", id, actorID, result)
	})
}

// CreateCourse создаёт курс, если parent program существует или не задан.
func (r *Postgres) CreateCourse(ctx context.Context, item domain.Course) (domain.Course, error) {
	if item.ProgramID != nil {
		exists, err := r.activeProgramExists(ctx, *item.ProgramID)
		if err != nil {
			return domain.Course{}, err
		}
		if !exists {
			return domain.Course{}, apperror.New(apperror.ProgramNotFound, "программа не найдена", 404)
		}
	}

	return writeCatalog(ctx, r.pool, func(tx pgx.Tx) (domain.Course, error) {
		t := courses
		statement := t.INSERT(t.ProgramID, t.Name, t.Slug, t.Description, t.Semester, t.YearNumber, t.Status, t.CreatedBy, t.UpdatedBy).
			VALUES(item.ProgramID, item.Name, item.Slug, item.Description, item.Semester, item.YearNumber, item.Status, item.CreatedBy, item.CreatedBy).
			RETURNING(courseColumns(t))
		row := db.QueryRow(ctx, tx, statement)
		result, err := scanCourse(row)
		if err != nil {
			return domain.Course{}, translateConstraint(err, apperror.CourseAlreadyExists)
		}

		return result, insertCatalogEvent(ctx, tx, "catalog.course.created", "course", result.ID, item.CreatedBy, result)
	})
}

// GetCourse возвращает активный курс по ID.
func (r *Postgres) GetCourse(ctx context.Context, id string) (domain.Course, error) {
	t := courses
	statement := r.catalogRead(t, publicCourses).SELECT(courseColumns(t)).
		WHERE(t.ID.EQ(db.UUID(id)).AND(t.DeletedAt.IS_NULL()))
	item, err := scanCourse(db.QueryRow(ctx, r.pool, statement))

	return item, translateNotFound(err, apperror.CourseNotFound)
}

// ListCourses возвращает активные курсы parent program или общий список.
func (r *Postgres) ListCourses(ctx context.Context, parentID string, options domain.ListOptions) ([]domain.Course, error) {
	rows, err := db.Query(ctx, r.pool, r.coursePage(parentID, options))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := make([]domain.Course, 0)
	for rows.Next() {
		item, scanErr := scanCourse(rows)
		if scanErr != nil {
			return nil, scanErr
		}
		result = append(result, item)
	}

	return result, rows.Err()
}

// UpdateCourse обновляет курс и пишет outbox event.
func (r *Postgres) UpdateCourse(ctx context.Context, item domain.Course) (domain.Course, error) {
	return writeCatalog(ctx, r.pool, func(tx pgx.Tx) (domain.Course, error) {
		t := courses
		current := t.ID.EQ(db.UUID(item.ID)).AND(t.DeletedAt.IS_NULL())
		var oldParent *string
		if err := db.QueryRow(ctx, tx, t.SELECT(t.ProgramID).WHERE(current).FOR(pg.UPDATE())).Scan(&oldParent); err != nil {
			return domain.Course{}, translateNotFound(err, apperror.CourseNotFound)
		}
		if item.KeepProgramID {
			item.ProgramID = oldParent
		}
		moved := !sameOptionalString(oldParent, item.ProgramID)
		if moved && item.ProgramID != nil {
			parent := programs
			var id string
			query := parent.SELECT(parent.ID).WHERE(parent.ID.EQ(db.UUID(item.ProgramID)).AND(parent.DeletedAt.IS_NULL())).FOR(pg.SHARE())
			if err := db.QueryRow(ctx, tx, query).Scan(&id); err != nil {
				return domain.Course{}, translateNotFound(err, apperror.ProgramNotFound)
			}
		}
		statement := t.UPDATE(t.ProgramID, t.Name, t.Slug, t.Description, t.Semester, t.YearNumber, t.UpdatedBy, t.UpdatedAt).
			SET(item.ProgramID, item.Name, item.Slug, item.Description, item.Semester, item.YearNumber, item.UpdatedBy, pg.NOW()).
			WHERE(current).
			RETURNING(courseColumns(t))
		result, err := scanCourse(db.QueryRow(ctx, tx, statement))
		if err != nil {
			return domain.Course{}, translateConstraint(translateNotFound(err, apperror.CourseNotFound), apperror.CourseAlreadyExists)
		}

		return result, insertCatalogEventWithReset(ctx, tx, "catalog.course.updated", "course", result.ID, item.UpdatedBy, result, moved)
	})
}

// DeleteCourse выполняет soft delete курса.
func (r *Postgres) DeleteCourse(ctx context.Context, id, actorID string) error {
	t := courses
	statement := catalogDelete(t, t.ID, t.UpdatedBy, t.UpdatedAt, t.DeletedAt, id, actorID)

	return r.softDelete(ctx, statement, "course", apperror.CourseNotFound, id, actorID)
}

// ChangeCourseStatus меняет status курса и пишет outbox event.
func (r *Postgres) ChangeCourseStatus(ctx context.Context, id string, status domain.Status, actorID string) (domain.Course, error) {
	return writeCatalog(ctx, r.pool, func(tx pgx.Tx) (domain.Course, error) {
		t := courses
		statement := t.UPDATE(t.Status, t.UpdatedBy, t.UpdatedAt).SET(status, actorID, pg.NOW()).
			WHERE(t.ID.EQ(db.UUID(id)).AND(t.DeletedAt.IS_NULL())).
			RETURNING(courseColumns(t))
		result, err := scanCourse(db.QueryRow(ctx, tx, statement))
		if err != nil {
			return domain.Course{}, translateConstraint(translateNotFound(err, apperror.CourseNotFound), apperror.CourseAlreadyExists)
		}

		return result, insertCatalogEvent(ctx, tx, "catalog.course.updated", "course", id, actorID, result)
	})
}

// CreateTopic создает тему, если курс существует или не задан.
func (r *Postgres) CreateTopic(ctx context.Context, item domain.Topic) (domain.Topic, error) {
	if item.CourseID != nil {
		exists, err := r.activeCourseExists(ctx, *item.CourseID)
		if err != nil {
			return domain.Topic{}, err
		}
		if !exists {
			return domain.Topic{}, apperror.New(apperror.CourseNotFound, "курс не найден", 404)
		}
	}

	return writeCatalog(ctx, r.pool, func(tx pgx.Tx) (domain.Topic, error) {
		if item.ParentTopicID != nil {
			if err := lockTopicTrees(ctx, tx, item.CourseID, item.CourseID); err != nil {
				return domain.Topic{}, err
			}
			if err := checkTopicMove(ctx, tx, nil, *item.ParentTopicID, item.CourseID); err != nil {
				return domain.Topic{}, err
			}
		}
		minutes, outcomes := topicLearningValues(item.LearningMetadata)
		t := topics
		statement := t.INSERT(t.CourseID, t.ParentTopicID, t.Title, t.Slug, t.Description, t.OrderIndex, t.Difficulty,
			t.Status, t.CreatedBy, t.UpdatedBy, t.EstimatedStudyMinutes, t.LearningOutcomes).
			VALUES(item.CourseID, item.ParentTopicID, item.Title, item.Slug, item.Description, item.OrderIndex,
				item.Difficulty, item.Status, item.CreatedBy, item.CreatedBy, minutes, learningOutcomes(outcomes)).
			RETURNING(topicColumns(t))
		row := db.QueryRow(ctx, tx, statement)
		result, err := scanTopic(row)
		if err != nil {
			return domain.Topic{}, translateConstraint(err, apperror.TopicAlreadyExists)
		}

		return result, insertCatalogEvent(ctx, tx, "catalog.topic.created", "topic", result.ID, item.CreatedBy, result)
	})
}

// GetTopic возвращает активную тему по ID.
func (r *Postgres) GetTopic(ctx context.Context, id string) (domain.Topic, error) {
	t := topics
	statement := r.catalogRead(t, publicTopics).SELECT(topicColumns(t)).
		WHERE(t.ID.EQ(db.UUID(id)).AND(t.DeletedAt.IS_NULL()))
	item, err := scanTopic(db.QueryRow(ctx, r.pool, statement))

	return item, translateNotFound(err, apperror.TopicNotFound)
}

// ListTopics возвращает активные темы parent course или общий список.
func (r *Postgres) ListTopics(ctx context.Context, parentID string, options domain.ListOptions) ([]domain.Topic, error) {
	rows, err := db.Query(ctx, r.pool, r.topicPage(parentID, options))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := make([]domain.Topic, 0)
	for rows.Next() {
		item, scanErr := scanTopic(rows)
		if scanErr != nil {
			return nil, scanErr
		}
		result = append(result, item)
	}

	return result, rows.Err()
}

func (r *Postgres) topicPage(parentID string, options domain.ListOptions) pg.Statement {
	t := topics
	scoped := strings.TrimSpace(parentID) != ""
	order := []pg.OrderByClause{t.OrderIndex.ASC(), t.Title.ASC(), t.ID.ASC()}
	condition := catalogFilter(t.DeletedAt, t.Status, t.Title, options)
	condition, longCondition := topicAfter(condition, options, scoped)
	if options.CursorPage {
		if scoped {
			parent := t.CourseID.EQ(db.UUID(parentID))
			condition = condition.AND(parent)
			if longCondition != nil {
				longCondition = longCondition.AND(parent)
			}
		}

		return cursorCatalogPage(r.catalogRead(t, publicTopics), topicColumns(t), condition, longCondition, t.Title, t.ID, t.OrderIndex, options)
	}
	if !scoped && !r.publicReads {
		// Сначала узкая страница ID, затем чтение остальных колонок этих строк.
		page := catalogPage(t.SELECT(t.ID).WHERE(condition).ORDER_BY(order...), options).AsTable("page")

		return t.INNER_JOIN(page, t.ID.EQ(t.ID.From(page))).SELECT(topicColumns(t)).ORDER_BY(order...)
	}
	if scoped {
		if r.publicReads {
			return publicCourseTopicPage(parentID, options)
		}
		condition = condition.AND(t.CourseID.EQ(db.UUID(parentID)))
	}
	if r.publicReads {
		return splitCatalogPage(publicTopics, topicColumns(t), condition, t.Title, t.ID, t.OrderIndex,
			int64(options.Limit), int64(options.Offset))
	}

	return catalogPage(r.catalogRead(t, publicTopics).SELECT(topicColumns(t)).WHERE(condition).ORDER_BY(order...), options)
}

func publicCourseTopicPage(parentID string, options domain.ListOptions) pg.Statement {
	t := topics
	course := db.UUID(parentID)
	inCourse := t.CourseID.EQ(course).AND(t.Status.EQ(enum.CatalogStatus.Active)).AND(t.DeletedAt.IS_NULL())
	parents := pg.CTE("parents").AS(t.SELECT(t.ParentTopicID).DISTINCT().
		WHERE(inCourse.AND(t.ParentTopicID.IS_NOT_NULL())))
	walk := pg.CTE("visible_parents")
	// Обходим только узлы с детьми. Листья не увеличивают рекурсивный набор,
	// а обход от корней исключает циклы и потомков скрытых родителей.
	roots := t.INNER_JOIN(parents, t.ID.EQ(t.ParentTopicID.From(parents))).
		SELECT(t.ID).WHERE(inCourse.AND(t.ParentTopicID.IS_NULL()))
	descendant := t.AS("descendant")
	hasChildren := descendant.SELECT(pg.Int32(1)).WHERE(descendant.CourseID.EQ(course).
		AND(descendant.Status.EQ(enum.CatalogStatus.Active)).AND(descendant.DeletedAt.IS_NULL()).
		AND(descendant.ParentTopicID.EQ(t.ID))).OFFSET(0)
	// Индексный поиск вместо повторного скана parents на каждом уровне длинной цепочки.
	child := pg.LATERAL(t.SELECT(t.ID).WHERE(inCourse.AND(t.ParentTopicID.EQ(t.ID.From(walk))).
		AND(pg.EXISTS(hasChildren))).OFFSET(0)).AS("child")
	walk.AS(roots.UNION_ALL(walk.CROSS_JOIN(child).SELECT(t.ID.From(child))))
	publicCourse := publicCourses.SELECT(pg.Int32(1)).WHERE(courses.ID.EQ(course))
	// Поиск применяется к итоговым темам, а не к их предкам.
	condition := catalogFilter(t.DeletedAt, t.Status, t.Title, options).AND(inCourse).
		AND(pg.EXISTS(publicCourse)).AND(t.ParentTopicID.IS_NULL().OR(t.ParentTopicID.IN(walk.SELECT(t.ID.From(walk)))))
	if options.Status != "" && options.Status != string(domain.StatusActive) {
		condition = pg.Bool(false)
	}

	return pg.WITH_RECURSIVE(parents, walk)(splitCatalogPage(t, topicColumns(t), condition,
		t.Title, t.ID, t.OrderIndex, int64(options.Limit), int64(options.Offset)))
}

func learningOutcomes(values []string) pg.Expression {
	if len(values) == 0 {
		values = []string{}
	}

	return pg.CAST(db.Param(values)).AS_TEXT_ARRAY()
}

// UpdateTopic обновляет тему и пишет outbox event.
func (r *Postgres) UpdateTopic(ctx context.Context, item domain.Topic) (domain.Topic, error) {
	return writeCatalog(ctx, r.pool, func(tx pgx.Tx) (domain.Topic, error) {
		t := topics
		current := t.ID.EQ(db.UUID(item.ID)).AND(t.DeletedAt.IS_NULL())
		oldCourse, oldParent, err := lockTopicForUpdate(ctx, tx, current, item.CourseID, item.KeepCourseID)
		if err != nil {
			return domain.Topic{}, err
		}
		if item.KeepCourseID {
			item.CourseID = oldCourse
		}
		if item.KeepParentTopicID {
			item.ParentTopicID = oldParent
		}
		courseChanged := !sameOptionalString(oldCourse, item.CourseID)
		if courseChanged {
			if checkErr := checkTopicCourseChange(ctx, tx, item.ID, item.CourseID); checkErr != nil {
				return domain.Topic{}, checkErr
			}
		}
		moved := courseChanged || !sameOptionalString(oldParent, item.ParentTopicID)
		if moved && item.ParentTopicID != nil {
			if checkErr := checkTopicMove(ctx, tx, &item.ID, *item.ParentTopicID, item.CourseID); checkErr != nil {
				return domain.Topic{}, checkErr
			}
		}

		columns := pg.ColumnList{t.CourseID, t.ParentTopicID, t.Title, t.Slug, t.Description, t.OrderIndex,
			t.Difficulty, t.UpdatedBy, t.UpdatedAt}
		values := []any{item.ParentTopicID, item.Title, item.Slug, item.Description, item.OrderIndex, item.Difficulty, item.UpdatedBy, pg.NOW()}
		if item.LearningMetadata != nil {
			columns = append(columns, t.EstimatedStudyMinutes, t.LearningOutcomes)
			values = append(values, item.LearningMetadata.EstimatedMinutes, learningOutcomes(item.LearningMetadata.Outcomes))
		}
		statement := t.UPDATE(columns).SET(item.CourseID, values...).WHERE(current).RETURNING(topicColumns(t))
		result, err := scanTopic(db.QueryRow(ctx, tx, statement))
		if err != nil {
			return domain.Topic{}, translateConstraint(translateNotFound(err, apperror.TopicNotFound), apperror.TopicAlreadyExists)
		}

		return result, insertCatalogEventWithReset(ctx, tx, "catalog.topic.updated", "topic", result.ID,
			item.UpdatedBy, result, moved)
	})
}

// DeleteTopic выполняет soft delete темы.
func (r *Postgres) DeleteTopic(ctx context.Context, id, actorID string) error {
	t := topics
	statement := catalogDelete(t, t.ID, t.UpdatedBy, t.UpdatedAt, t.DeletedAt, id, actorID)

	return r.softDelete(ctx, statement, "topic", apperror.TopicNotFound, id, actorID)
}

// ChangeTopicStatus меняет status темы и пишет outbox event.
func (r *Postgres) ChangeTopicStatus(ctx context.Context, id string, status domain.Status, actorID string) (domain.Topic, error) {
	return writeCatalog(ctx, r.pool, func(tx pgx.Tx) (domain.Topic, error) {
		t := topics
		statement := t.UPDATE(t.Status, t.UpdatedBy, t.UpdatedAt).SET(status, actorID, pg.NOW()).
			WHERE(t.ID.EQ(db.UUID(id)).AND(t.DeletedAt.IS_NULL())).
			RETURNING(topicColumns(t))
		result, err := scanTopic(db.QueryRow(ctx, tx, statement))
		if err != nil {
			return domain.Topic{}, translateConstraint(translateNotFound(err, apperror.TopicNotFound), apperror.TopicAlreadyExists)
		}

		return result, insertCatalogEvent(ctx, tx, "catalog.topic.updated", "topic", id, actorID, result)
	})
}

// AddPrerequisite проверяет граф, добавляет связь и записывает событие.
func (r *Postgres) AddPrerequisite(ctx context.Context, item domain.TopicPrerequisite, actorID string) (domain.TopicPrerequisite, error) {
	return writeCatalog(ctx, r.pool, func(tx pgx.Tx) (domain.TopicPrerequisite, error) {
		courseID, err := lockPrerequisiteGraph(ctx, tx, item.TopicID)
		if err != nil {
			return domain.TopicPrerequisite{}, translateNotFound(err, apperror.TopicNotFound)
		}
		if checkErr := checkPrerequisite(ctx, tx, item, courseID); checkErr != nil {
			return domain.TopicPrerequisite{}, checkErr
		}
		t := prerequisites
		statement := t.INSERT(t.TopicID, t.PrerequisiteTopicID).VALUES(item.TopicID, item.PrerequisiteTopicID).
			RETURNING(t.TopicID, t.PrerequisiteTopicID, t.CreatedAt)
		err = db.QueryRow(ctx, tx, statement).
			Scan(&item.TopicID, &item.PrerequisiteTopicID, &item.CreatedAt)
		if err != nil {
			return domain.TopicPrerequisite{}, translateConstraint(err, apperror.InvalidTopicPrerequisite)
		}

		return item, insertCatalogEvent(ctx, tx, "catalog.topic.prerequisite.added", "topic", item.TopicID, actorID, item)
	})
}

// RemovePrerequisite удаляет связь prerequisite и пишет outbox event.
func (r *Postgres) RemovePrerequisite(ctx context.Context, topicID, prerequisiteID, actorID string) error {
	return pgx.BeginFunc(ctx, r.pool, func(tx pgx.Tx) error {
		if _, err := lockPrerequisiteGraph(ctx, tx, topicID); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return apperror.New(apperror.InvalidTopicPrerequisite, "пререквизит не найден", 404)
			}

			return err
		}
		t := prerequisites
		statement := t.DELETE().WHERE(t.TopicID.EQ(db.UUID(topicID)).AND(t.PrerequisiteTopicID.EQ(db.UUID(prerequisiteID))))
		tag, err := db.Exec(ctx, tx, statement)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return apperror.New(apperror.InvalidTopicPrerequisite, "пререквизит не найден", 404)
		}

		return insertCatalogEvent(ctx, tx, "catalog.topic.prerequisite.removed", "topic", topicID, actorID, map[string]string{"prerequisite_topic_id": prerequisiteID})
	})
}

// ListPrerequisites возвращает prerequisites темы.
func (r *Postgres) ListPrerequisites(ctx context.Context, topicID string) ([]domain.TopicPrerequisite, error) {
	t := prerequisites
	condition := t.TopicID.EQ(db.UUID(topicID))
	if r.publicReads {
		condition = condition.AND(pg.EXISTS(publicTopics.SELECT(pg.Int32(1)).WHERE(topics.ID.EQ(t.TopicID)))).
			AND(pg.EXISTS(publicTopics.SELECT(pg.Int32(1)).WHERE(topics.ID.EQ(t.PrerequisiteTopicID))))
	}
	statement := t.SELECT(t.TopicID, t.PrerequisiteTopicID, t.CreatedAt).WHERE(condition).
		ORDER_BY(t.CreatedAt.ASC(), t.PrerequisiteTopicID.ASC())
	rows, err := db.Query(ctx, r.pool, statement)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := make([]domain.TopicPrerequisite, 0)
	for rows.Next() {
		var item domain.TopicPrerequisite
		if err := rows.Scan(&item.TopicID, &item.PrerequisiteTopicID, &item.CreatedAt); err != nil {
			return nil, err
		}
		result = append(result, item)
	}

	return result, rows.Err()
}

// ValidateBinding проверяет существование и согласованность partial/full catalog binding.
func (r *Postgres) ValidateBinding(ctx context.Context, binding domain.Binding) (bool, error) {
	if binding.UniversityID != nil {
		exists, err := r.activeUniversityExists(ctx, *binding.UniversityID)
		if err != nil || !exists {
			return exists, err
		}
	}

	var programUniversityID *string
	if binding.ProgramID != nil {
		parentID, exists, err := r.activeProgramUniversityID(ctx, *binding.ProgramID)
		if err != nil || !exists {
			return exists, err
		}
		programUniversityID = parentID
		if binding.UniversityID != nil && !sameOptionalString(programUniversityID, binding.UniversityID) {
			return false, nil
		}
	}

	var courseProgramID *string
	if binding.CourseID != nil {
		parentID, exists, err := r.activeCourseProgramID(ctx, *binding.CourseID)
		if err != nil || !exists {
			return exists, err
		}
		courseProgramID = parentID
		if binding.ProgramID != nil && !sameOptionalString(courseProgramID, binding.ProgramID) {
			return false, nil
		}
	}

	if binding.TopicID != nil {
		parentID, exists, err := r.activeTopicCourseID(ctx, *binding.TopicID)
		if err != nil || !exists {
			return exists, err
		}
		if binding.CourseID != nil && !sameOptionalString(parentID, binding.CourseID) {
			return false, nil
		}
	}

	return true, nil
}

// activeUniversityExists проверяет, что университет существует и не удалён.
func (r *Postgres) activeUniversityExists(ctx context.Context, id string) (bool, error) {
	t := universities
	statement := pg.SELECT(pg.EXISTS(r.catalogRead(t, publicUniversities).SELECT(pg.Int32(1)).
		WHERE(t.ID.EQ(db.UUID(id)).AND(t.DeletedAt.IS_NULL()))))
	var exists bool
	err := db.QueryRow(ctx, r.pool, statement).Scan(&exists)

	return exists, err
}

// activeProgramExists проверяет, что программа существует и не удалена.
func (r *Postgres) activeProgramExists(ctx context.Context, id string) (bool, error) {
	t := programs
	statement := pg.SELECT(pg.EXISTS(t.SELECT(pg.Int32(1)).
		WHERE(t.ID.EQ(db.UUID(id)).AND(t.DeletedAt.IS_NULL()))))
	var exists bool
	err := db.QueryRow(ctx, r.pool, statement).Scan(&exists)

	return exists, err
}

// activeCourseExists проверяет, что курс существует и не удалён.
func (r *Postgres) activeCourseExists(ctx context.Context, id string) (bool, error) {
	t := courses
	statement := pg.SELECT(pg.EXISTS(t.SELECT(pg.Int32(1)).
		WHERE(t.ID.EQ(db.UUID(id)).AND(t.DeletedAt.IS_NULL()))))
	var exists bool
	err := db.QueryRow(ctx, r.pool, statement).Scan(&exists)

	return exists, err
}

// activeProgramUniversityID возвращает university_id активной программы.
func (r *Postgres) activeProgramUniversityID(ctx context.Context, id string) (*string, bool, error) {
	t := programs
	statement := r.catalogRead(t, publicPrograms).SELECT(t.UniversityID).
		WHERE(t.ID.EQ(db.UUID(id)).AND(t.DeletedAt.IS_NULL()))
	var parentID *string
	if err := db.QueryRow(ctx, r.pool, statement).Scan(&parentID); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, false, nil
		}

		return nil, false, err
	}

	return parentID, true, nil
}

// activeCourseProgramID возвращает program_id активного курса.
func (r *Postgres) activeCourseProgramID(ctx context.Context, id string) (*string, bool, error) {
	t := courses
	statement := r.catalogRead(t, publicCourses).SELECT(t.ProgramID).
		WHERE(t.ID.EQ(db.UUID(id)).AND(t.DeletedAt.IS_NULL()))
	var parentID *string
	if err := db.QueryRow(ctx, r.pool, statement).Scan(&parentID); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, false, nil
		}

		return nil, false, err
	}

	return parentID, true, nil
}

// activeTopicCourseID возвращает course_id активной темы.
func (r *Postgres) activeTopicCourseID(ctx context.Context, id string) (*string, bool, error) {
	t := topics
	statement := r.catalogRead(t, publicTopics).SELECT(t.CourseID).
		WHERE(t.ID.EQ(db.UUID(id)).AND(t.DeletedAt.IS_NULL()))
	var parentID *string
	if err := db.QueryRow(ctx, r.pool, statement).Scan(&parentID); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, false, nil
		}

		return nil, false, err
	}

	return parentID, true, nil
}

// sameOptionalString сравнивает nullable строки для проверки связей catalog hierarchy.
func sameOptionalString(left, right *string) bool {
	if left == nil || strings.TrimSpace(*left) == "" {
		return right == nil || strings.TrimSpace(*right) == ""
	}
	if right == nil || strings.TrimSpace(*right) == "" {
		return false
	}

	return *left == *right
}

func catalogDelete(t pg.Table, idColumn, updatedBy pg.ColumnString, updatedAt, deletedAt pg.ColumnTimestampz, id, actorID string) pg.UpdateStatement {
	return t.UPDATE(deletedAt, updatedAt, updatedBy).SET(pg.NOW(), pg.NOW(), actorID).
		WHERE(idColumn.EQ(db.UUID(id)).AND(deletedAt.IS_NULL()))
}

// softDelete применяет подготовленное изменение и пишет outbox event.
func (r *Postgres) softDelete(ctx context.Context, statement pg.UpdateStatement, aggregate, code, id, actorID string) error {
	return pgx.BeginFunc(ctx, r.pool, func(tx pgx.Tx) error {
		tag, err := db.Exec(ctx, tx, statement)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return apperror.New(code, "объект не найден", 404)
		}
		if aggregate == aggregateUniversity {
			var hasLogo bool
			t := universities
			check := t.SELECT(t.LogoFileID.IS_NOT_NULL()).WHERE(t.ID.EQ(db.UUID(id)))
			if err := db.QueryRow(ctx, tx, check).Scan(&hasLogo); err != nil {
				return err
			}
			if hasLogo {
				if err := putLogoBinding(ctx, tx, id, nil, actorID); err != nil {
					return err
				}
			}
		}

		return insertCatalogEvent(ctx, tx, "catalog."+aggregate+".deleted", aggregate, id, actorID, map[string]string{"id": id})
	})
}

// scanner описывает общий contract pgx.Row и pgx.Rows для scan helpers.
type scanner interface {
	Scan(dest ...any) error
}

// scanUniversity считывает строку PostgreSQL в domain.University.
func scanUniversity(row scanner) (domain.University, error) {
	var item domain.University
	err := row.Scan(&item.ID, &item.Name, &item.ShortName, &item.City, &item.Country, &item.WebsiteURL, &item.LogoFileID, &item.Status, &item.CreatedBy, &item.UpdatedBy, &item.CreatedAt, &item.UpdatedAt, &item.DeletedAt)

	return item, err
}

// scanProgram считывает строку PostgreSQL в domain.Program.
func scanProgram(row scanner) (domain.Program, error) {
	var item domain.Program
	err := row.Scan(&item.ID, &item.UniversityID, &item.Name, &item.ShortName, &item.Faculty, &item.DegreeLevel, &item.StartYear, &item.Status, &item.CreatedBy, &item.UpdatedBy, &item.CreatedAt, &item.UpdatedAt, &item.DeletedAt)

	return item, err
}

// scanCourse считывает строку PostgreSQL в domain.Course.
func scanCourse(row scanner) (domain.Course, error) {
	var item domain.Course
	err := row.Scan(&item.ID, &item.ProgramID, &item.Name, &item.Slug, &item.Description, &item.Semester, &item.YearNumber, &item.Status, &item.CreatedBy, &item.UpdatedBy, &item.CreatedAt, &item.UpdatedAt, &item.DeletedAt)

	return item, err
}

// scanTopic считывает строку PostgreSQL в domain.Topic.
func scanTopic(row scanner) (domain.Topic, error) {
	var item domain.Topic
	var metadata domain.TopicLearningMetadata
	err := row.Scan(&item.ID, &item.CourseID, &item.ParentTopicID, &item.Title, &item.Slug, &item.Description,
		&item.OrderIndex, &item.Difficulty, &item.Status, &item.CreatedBy, &item.UpdatedBy, &item.CreatedAt,
		&item.UpdatedAt, &item.DeletedAt, &metadata.EstimatedMinutes, &metadata.Outcomes)
	if metadata.EstimatedMinutes != nil || len(metadata.Outcomes) != 0 {
		item.LearningMetadata = &metadata
	}

	return item, err
}

func topicLearningValues(metadata *domain.TopicLearningMetadata) (*int, []string) {
	if metadata == nil {
		return nil, nil
	}

	return metadata.EstimatedMinutes, metadata.Outcomes
}

// translateNotFound преобразует pgx.ErrNoRows в публичную not-found ошибку Entities.
func translateNotFound(err error, code string) error {
	if errors.Is(err, pgx.ErrNoRows) {
		return apperror.New(code, "объект не найден", 404)
	}

	return err
}

// translateConstraint преобразует PostgreSQL constraint violations в публичную ошибку Entities.
func translateConstraint(err error, code string) error {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && (pgErr.Code == "23505" || pgErr.Code == "23514" || pgErr.Code == "23503") {
		message := strings.TrimSpace(pgErr.ConstraintName)
		if message == "" {
			message = "нарушено ограничение данных"
		}

		return apperror.New(code, message, 409)
	}

	return err
}
