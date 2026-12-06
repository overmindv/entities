-- +goose NO TRANSACTION
-- +goose Up
-- Повтор не должен искать удаляемый индекс в соседней схеме.
-- +goose StatementBegin
DO $$
BEGIN
    IF cardinality(current_schemas(FALSE)) <> 1 THEN
        RAISE EXCEPTION 'Topic index migration requires a single-schema search_path';
    END IF;
END
$$;
-- +goose StatementEnd

CREATE INDEX CONCURRENTLY IF NOT EXISTS topics_public_short_page_idx
    ON topics (order_index, title, id)
    WHERE status = 'active' AND deleted_at IS NULL AND octet_length(title) <= 1024;
CREATE INDEX CONCURRENTLY IF NOT EXISTS topics_public_long_page_idx
    ON topics (order_index, id)
    WHERE status = 'active' AND deleted_at IS NULL AND octet_length(title) > 1024;

-- +goose StatementBegin
DO $$
DECLARE
    expected RECORD;
    actual RECORD;
    wanted_predicate TEXT;
BEGIN
    FOR expected IN SELECT * FROM (VALUES
        ('topics_public_short_page_idx', ARRAY['order_index', 'title', 'id'], FALSE, FALSE),
        ('topics_public_long_page_idx', ARRAY['order_index', 'id'], TRUE, FALSE),
        ('topics_public_page_idx', ARRAY['order_index', 'title', 'id'], FALSE, TRUE)
    ) AS definitions(index_name, columns, long_key, retiring) LOOP
        SELECT i.*, am.amname, c.reloptions INTO actual
        FROM pg_index i
        JOIN pg_class c ON c.oid = i.indexrelid
        JOIN pg_am am ON am.oid = c.relam
        WHERE i.indexrelid = to_regclass(format('%I.%I', current_schema(), expected.index_name));
        IF NOT FOUND AND expected.retiring THEN
            CONTINUE;
        END IF;
        wanted_predicate := '((status = ''active''::catalog_status) AND (deleted_at IS NULL))';
        IF NOT expected.retiring THEN
            wanted_predicate := format('((status = ''active''::catalog_status) AND (deleted_at IS NULL) AND (octet_length(title) %s 1024))',
                CASE WHEN expected.long_key THEN '>' ELSE '<=' END);
        END IF;
        IF NOT FOUND OR (NOT expected.retiring AND (NOT actual.indisvalid OR NOT actual.indisready OR NOT actual.indislive))
            OR actual.indrelid <> to_regclass(format('%I.topics', current_schema()))
            OR actual.amname <> 'btree' OR actual.indisunique OR actual.indisexclusion
            OR actual.indnatts <> cardinality(expected.columns)
            OR actual.indnkeyatts <> cardinality(expected.columns)
            OR actual.indexprs IS NOT NULL OR actual.reloptions IS NOT NULL
            OR pg_get_expr(actual.indpred, actual.indrelid) IS DISTINCT FROM wanted_predicate
            OR EXISTS (
                SELECT 1 FROM unnest(actual.indkey) WITH ORDINALITY AS key(attnum, n)
                LEFT JOIN pg_attribute a ON a.attrelid = actual.indrelid AND a.attnum = key.attnum
                LEFT JOIN pg_opclass op ON op.oid = actual.indclass[key.n - 1]
                WHERE a.attname IS DISTINCT FROM expected.columns[key.n]
                    OR actual.indoption[key.n - 1] <> 0
                    OR actual.indcollation[key.n - 1] IS DISTINCT FROM a.attcollation
                    OR NOT op.opcdefault OR op.opcintype <> a.atttypid
            ) THEN
            RAISE EXCEPTION 'Topic pagination index % is invalid or has an unexpected definition; inspect it before retrying', expected.index_name;
        END IF;
    END LOOP;
END
$$;
-- +goose StatementEnd

DROP INDEX CONCURRENTLY IF EXISTS topics_public_page_idx;
ANALYZE topics;

-- +goose Down
-- Старый полный ключ снова запретит публикацию уже сохраненных длинных заголовков.
-- +goose StatementBegin
DO $$
BEGIN
    RAISE EXCEPTION 'Topic title index migration is forward-only; keep this schema when rolling back the application';
END
$$;
-- +goose StatementEnd
