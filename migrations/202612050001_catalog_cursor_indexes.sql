-- +goose NO TRANSACTION
-- +goose Up
CREATE INDEX CONCURRENTLY IF NOT EXISTS universities_cursor_idx
    ON universities (name, id) WHERE deleted_at IS NULL AND octet_length(name) <= 1024;
CREATE INDEX CONCURRENTLY IF NOT EXISTS programs_cursor_idx
    ON programs (name, id) WHERE deleted_at IS NULL AND octet_length(name) <= 1024;
CREATE INDEX CONCURRENTLY IF NOT EXISTS programs_parent_cursor_idx
    ON programs (university_id, name, id) WHERE deleted_at IS NULL AND octet_length(name) <= 1024;
CREATE INDEX CONCURRENTLY IF NOT EXISTS courses_cursor_idx
    ON courses (name, id) WHERE deleted_at IS NULL AND octet_length(name) <= 1024;
CREATE INDEX CONCURRENTLY IF NOT EXISTS courses_parent_cursor_idx
    ON courses (program_id, name, id) WHERE deleted_at IS NULL AND octet_length(name) <= 1024;
CREATE INDEX CONCURRENTLY IF NOT EXISTS topics_cursor_idx
    ON topics (order_index, title, id) WHERE deleted_at IS NULL AND octet_length(title) <= 1024;
CREATE INDEX CONCURRENTLY IF NOT EXISTS topics_parent_cursor_idx
    ON topics (course_id, order_index, title, id) WHERE deleted_at IS NULL AND octet_length(title) <= 1024;

CREATE INDEX CONCURRENTLY IF NOT EXISTS universities_long_cursor_idx
    ON universities (id) WHERE deleted_at IS NULL AND octet_length(name) > 1024;
CREATE INDEX CONCURRENTLY IF NOT EXISTS programs_long_cursor_idx
    ON programs (id) WHERE deleted_at IS NULL AND octet_length(name) > 1024;
CREATE INDEX CONCURRENTLY IF NOT EXISTS courses_long_cursor_idx
    ON courses (id) WHERE deleted_at IS NULL AND octet_length(name) > 1024;
CREATE INDEX CONCURRENTLY IF NOT EXISTS topics_long_cursor_idx
    ON topics (id) WHERE deleted_at IS NULL AND octet_length(title) > 1024;

CREATE STATISTICS IF NOT EXISTS universities_cursor_key_size ON (octet_length(name)) FROM universities;
CREATE STATISTICS IF NOT EXISTS programs_cursor_key_size ON (octet_length(name)) FROM programs;
CREATE STATISTICS IF NOT EXISTS courses_cursor_key_size ON (octet_length(name)) FROM courses;
CREATE STATISTICS IF NOT EXISTS topics_cursor_key_size ON (octet_length(title)) FROM topics;

-- +goose StatementBegin
DO $$
DECLARE
    expected RECORD;
    actual RECORD;
    wanted_predicate TEXT;
BEGIN
    FOR expected IN SELECT * FROM (VALUES
        ('universities_cursor_idx', 'universities', ARRAY['name', 'id'], 'name', FALSE),
        ('programs_cursor_idx', 'programs', ARRAY['name', 'id'], 'name', FALSE),
        ('programs_parent_cursor_idx', 'programs', ARRAY['university_id', 'name', 'id'], 'name', FALSE),
        ('courses_cursor_idx', 'courses', ARRAY['name', 'id'], 'name', FALSE),
        ('courses_parent_cursor_idx', 'courses', ARRAY['program_id', 'name', 'id'], 'name', FALSE),
        ('topics_cursor_idx', 'topics', ARRAY['order_index', 'title', 'id'], 'title', FALSE),
        ('topics_parent_cursor_idx', 'topics', ARRAY['course_id', 'order_index', 'title', 'id'], 'title', FALSE),
        ('universities_long_cursor_idx', 'universities', ARRAY['id'], 'name', TRUE),
        ('programs_long_cursor_idx', 'programs', ARRAY['id'], 'name', TRUE),
        ('courses_long_cursor_idx', 'courses', ARRAY['id'], 'name', TRUE),
        ('topics_long_cursor_idx', 'topics', ARRAY['id'], 'title', TRUE)
    ) AS definitions(index_name, table_name, columns, key_column, long_key) LOOP
        wanted_predicate := format('((deleted_at IS NULL) AND (octet_length(%I) %s 1024))',
            expected.key_column, CASE WHEN expected.long_key THEN '>' ELSE '<=' END);
        SELECT i.*, am.amname INTO actual
        FROM pg_index i
        JOIN pg_class c ON c.oid = i.indexrelid
        JOIN pg_am am ON am.oid = c.relam
        WHERE i.indexrelid = to_regclass(format('%I.%I', current_schema(), expected.index_name));
        IF NOT FOUND OR NOT actual.indisvalid OR NOT actual.indisready OR NOT actual.indislive
            OR actual.indrelid <> to_regclass(format('%I.%I', current_schema(), expected.table_name))
            OR actual.amname <> 'btree' OR actual.indisunique OR actual.indisexclusion
            OR actual.indnatts <> cardinality(expected.columns)
            OR actual.indnkeyatts <> cardinality(expected.columns)
            OR actual.indexprs IS NOT NULL
            OR pg_get_expr(actual.indpred, actual.indrelid) IS DISTINCT FROM wanted_predicate
            OR EXISTS (
                SELECT 1 FROM unnest(actual.indkey) WITH ORDINALITY AS key(attnum, n)
                LEFT JOIN pg_attribute a ON a.attrelid = actual.indrelid AND a.attnum = key.attnum
                LEFT JOIN pg_opclass op ON op.oid = actual.indclass[key.n - 1]
                WHERE a.attname IS DISTINCT FROM expected.columns[key.n]
                    OR actual.indoption[key.n - 1] <> 0
                    OR actual.indcollation[key.n - 1] <> a.attcollation
                    OR NOT op.opcdefault OR op.opcintype <> a.atttypid
            ) THEN
            RAISE EXCEPTION 'Catalog cursor index % is invalid or has an unexpected definition; inspect it before retrying', expected.index_name;
        END IF;
    END LOOP;
    FOR expected IN SELECT * FROM (VALUES
        ('universities_cursor_key_size', 'universities', 'name'),
        ('programs_cursor_key_size', 'programs', 'name'),
        ('courses_cursor_key_size', 'courses', 'name'),
        ('topics_cursor_key_size', 'topics', 'title')
    ) AS definitions(stats_name, table_name, key_column) LOOP
        IF NOT EXISTS (
            SELECT 1 FROM pg_statistic_ext s
            WHERE s.stxnamespace = current_schema()::regnamespace
              AND s.stxname = expected.stats_name
              AND s.stxrelid = to_regclass(format('%I.%I', current_schema(), expected.table_name))
              AND cardinality(s.stxkeys) = 0
              AND pg_get_expr(s.stxexprs, s.stxrelid) = format('octet_length(%I)', expected.key_column)
        ) THEN
            RAISE EXCEPTION 'Catalog cursor statistics % have an unexpected definition', expected.stats_name;
        END IF;
    END LOOP;
END
$$;
-- +goose StatementEnd

ANALYZE universities;
ANALYZE programs;
ANALYZE courses;
ANALYZE topics;

-- +goose Down
DROP STATISTICS IF EXISTS topics_cursor_key_size;
DROP STATISTICS IF EXISTS courses_cursor_key_size;
DROP STATISTICS IF EXISTS programs_cursor_key_size;
DROP STATISTICS IF EXISTS universities_cursor_key_size;
DROP INDEX CONCURRENTLY IF EXISTS topics_long_cursor_idx;
DROP INDEX CONCURRENTLY IF EXISTS courses_long_cursor_idx;
DROP INDEX CONCURRENTLY IF EXISTS programs_long_cursor_idx;
DROP INDEX CONCURRENTLY IF EXISTS universities_long_cursor_idx;
DROP INDEX CONCURRENTLY IF EXISTS topics_parent_cursor_idx;
DROP INDEX CONCURRENTLY IF EXISTS topics_cursor_idx;
DROP INDEX CONCURRENTLY IF EXISTS courses_parent_cursor_idx;
DROP INDEX CONCURRENTLY IF EXISTS courses_cursor_idx;
DROP INDEX CONCURRENTLY IF EXISTS programs_parent_cursor_idx;
DROP INDEX CONCURRENTLY IF EXISTS programs_cursor_idx;
DROP INDEX CONCURRENTLY IF EXISTS universities_cursor_idx;
