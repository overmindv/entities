# Docker-сборка Entities

`.dockerignore` работает как allowlist. В `COPY . .` доступны только go.mod,
go.sum, Go-файлы cmd/entities и runtime-пакетов internal, а также SQL-миграции
с префиксом YYYYMMDDNNNN. Тесты, testdata, internal/cmd, скрытые каталоги,
bin/tmp/reports/logs и произвольные файлы за пределами списка исключены.
`.env.example` сборке не нужен и тоже исключен.

Это фильтр файлов, не проверка содержимого исходников. Секреты внутри разрешенного
Go/SQL-файла нужно обнаруживать отдельно. Dockerfile и .dockerignore Docker читает
как управляющие файлы сборки, даже если они недоступны для COPY
([правила Docker](https://docs.docker.com/build/concepts/context/#dockerignore-files)).
Если появится go:embed или новый ресурс runtime, сначала добавить точное правило
и положительный случай в тест, затем проверить production Dockerfile.
Файл Dockerfile.dockerignore переопределяет общую политику, поэтому проверка
отклоняет его появление до явного обновления теста.

```sh
docker buildx build --load -t entities:local .
make docker-context-check
```

Тест создает собственный временный каталог только с синтетическими файлами.
Настоящие .env, Git-конфигурация и локальные каталоги не читаются. Docker выполняет
COPY в scratch-stage и экспортирует результат. Проверяется точный набор файлов,
отсутствие симлинков и запрещенных тестовых файлов; парсер ignore не дублируется.
В CI после проверки контекста также собирается production Dockerfile:
это обнаруживает, например, новый go:embed без разрешенного ресурса.

Для выбранного локального builder:

```sh
DOCKER_CONTEXT_BUILDER=ovm331-limited make docker-context-check
```

В Windows запускать из Git Bash; без make подойдет
`sh tests/contract/docker_context_test.sh`. Для этого файла закреплен LF в
`.gitattributes`, в том числе при core.autocrlf=true. Проверка не требует PostgreSQL/Kafka,
не запускает сервисы и не удаляет образы, тома или данные. Удаляется только
собственный временный каталог. Базовый образ scratch не требует скачивания.

## Проверка изменения

На одинаковом LF-checkout с синтетическим backup.sql размером 1 MiB Docker
передал 1.69 MB без фильтра и 344.97 kB с фильтром. Сборка использовала один
builder с лимитами 2 CPU / 3 GiB и прогретым кешем зависимостей. Это сравнение
контекста, а не cold-build benchmark.

Production Dockerfile собрал до и после один и тот же образ
`sha256:5db924d6148118392e1b0daf04997d9cc11aa64aa3a00186e96f1a24302e7e37`.
Проверены non-root, миграции из образа, запуск с отдельными PostgreSQL 18 и
Kafka 4.3.1, ответы /health, /ready и курсорная страница /v1/courses.
Тестовые контейнеры не публиковали порты и не использовали постоянные тома.
