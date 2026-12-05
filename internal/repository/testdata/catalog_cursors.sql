INSERT INTO universities (id, name, status, created_by, updated_by)
SELECT ('11000000-0000-4000-8000-' || lpad(n::text, 12, '0'))::uuid,
       'University ' || lpad(n::text, 6, '0') || CASE WHEN n <= 128 THEN ' property' ELSE '' END,
       'active', 'ffffffff-ffff-4fff-8fff-ffffffffffff', 'ffffffff-ffff-4fff-8fff-ffffffffffff'
FROM generate_series(1, 100000) AS n;

INSERT INTO programs (id, university_id, name, status, created_by, updated_by)
SELECT ('22000000-0000-4000-8000-' || lpad(n::text, 12, '0'))::uuid,
       '11000000-0000-4000-8000-000000000001',
       'Program ' || lpad(n::text, 6, '0') || CASE WHEN n <= 128 THEN ' property' ELSE '' END,
       'active', 'ffffffff-ffff-4fff-8fff-ffffffffffff', 'ffffffff-ffff-4fff-8fff-ffffffffffff'
FROM generate_series(1, 100000) AS n;

INSERT INTO courses (id, program_id, name, slug, status, created_by, updated_by)
SELECT ('33000000-0000-4000-8000-' || lpad(n::text, 12, '0'))::uuid,
       '22000000-0000-4000-8000-000000000001',
       'Course ' || lpad((n / 2)::text, 6, '0') || CASE WHEN n <= 128 THEN ' property' ELSE '' END,
       'course-' || n, 'active', 'ffffffff-ffff-4fff-8fff-ffffffffffff', 'ffffffff-ffff-4fff-8fff-ffffffffffff'
FROM generate_series(1, 100000) AS n;

INSERT INTO topics (id, course_id, title, slug, order_index, status, created_by, updated_by)
SELECT ('44000000-0000-4000-8000-' || lpad(n::text, 12, '0'))::uuid,
       '33000000-0000-4000-8000-000000000001',
       'Topic ' || lpad((n / 2)::text, 6, '0') || CASE WHEN n <= 128 THEN ' property' ELSE '' END,
       'topic-' || n, n / 1000, 'active', 'ffffffff-ffff-4fff-8fff-ffffffffffff', 'ffffffff-ffff-4fff-8fff-ffffffffffff'
FROM generate_series(1, 100000) AS n;

INSERT INTO universities (name, status, created_by, updated_by)
SELECT 'Same property name', 'draft', 'ffffffff-ffff-4fff-8fff-ffffffffffff', 'ffffffff-ffff-4fff-8fff-ffffffffffff'
FROM generate_series(1, 2);

INSERT INTO programs (university_id, name, status, created_by, updated_by)
SELECT '11000000-0000-4000-8000-000000000001', 'Same property name', 'draft',
       'ffffffff-ffff-4fff-8fff-ffffffffffff', 'ffffffff-ffff-4fff-8fff-ffffffffffff'
FROM generate_series(1, 2);
