#!/bin/sh
set -eu
export LC_ALL=C
cd "$(dirname "$0")/../.."

if test -e Dockerfile.dockerignore || test -L Dockerfile.dockerignore; then
    echo 'Update the context check before adding a Dockerfile-specific ignore file' >&2
    exit 1
fi

temp_root=$(cd "${TMPDIR:-/tmp}" && pwd -P)
dir=$(mktemp -d "$temp_root/entities-docker-context.XXXXXXXX")
dir=$(cd "$dir" && pwd -P)
cleanup() {
    case "$dir" in
        "$temp_root"/entities-docker-context.*) rm -rf "$dir" ;;
        *) echo 'Refusing to remove an unexpected fixture path' >&2; return 1 ;;
    esac
}
trap cleanup EXIT
trap 'exit 1' HUP INT TERM

context=$dir/context
output=$dir/export
mkdir -p "$context/cmd/entities" "$context/internal/domain" \
    "$context/internal/adapter/postgres/generated/table" "$context/migrations"
cp .dockerignore "$context/.dockerignore"
printf 'module fixture\n' > "$context/go.mod"
printf 'fixture checksum\n' > "$context/go.sum"
printf 'package main\n' > "$context/cmd/entities/main.go"
printf 'package domain\n' > "$context/internal/domain/entity.go"
printf 'package table\n' > "$context/internal/adapter/postgres/generated/table/example.go"
printf 'SELECT 1;\n' > "$context/migrations/202601010001_fixture.sql"

# Фикстура проверяет и неизвестные пути, и Go-файлы внутри запрещенных каталогов.
for path in .env .env.local .env.example .git/config .agents/policy.go \
    .codex/state.go .claude/settings .gemini/settings .vscode/settings.json \
    .idea/workspace.xml .codegraph/index .tmp/local.go tmp/local.go \
    bin/entities reports/result.log logs/debug.log backup.sql other/main.go \
    cmd/another/main.go cmd/entities/main_test.go cmd/entities/.private/config.go \
    internal/domain/.env.go internal/domain/entity_test.go internal/.git/private.go \
    internal/.codex/private.go internal/tmp/private.go internal/bin/private.go \
    internal/reports/private.go internal/logs/private.go internal/cmd/jetgen/main.go \
    internal/repository/testdata/private.go internal/domain/unlisted.json \
    cmd/entities/local.txt migrations/dump.sql
do
    mkdir -p "$(dirname "$context/$path")"
    printf 'ignored build fixture\n' > "$context/$path"
done
mkdir -p "$context/.tmp"
dd if=/dev/zero of="$context/.tmp/padding" bs=1024 count=1024 2>/dev/null
printf 'FROM scratch\nCOPY . /context\n' > "$dir/check.Dockerfile"

docker_path() {
    if command -v cygpath >/dev/null 2>&1; then
        cygpath -m "$1"
    else
        printf '%s\n' "$1"
    fi
}
set -- buildx build --no-cache --progress plain --file "$(docker_path "$dir/check.Dockerfile")" \
    --output "type=local,dest=$(docker_path "$output")"
if test -n "${DOCKER_CONTEXT_BUILDER:-}"; then
    set -- "$@" --builder "$DOCKER_CONTEXT_BUILDER"
fi
if ! MSYS_NO_PATHCONV=1 docker "$@" "$(docker_path "$context")" > "$dir/build.log" 2>&1; then
    sed -n '1,120p' "$dir/build.log" >&2
    exit 1
fi
sed -n '1,120p' "$dir/build.log"

if ! test -d "$output/context"; then
    echo 'Docker did not export the fixture context' >&2
    exit 1
fi
find "$output/context" -type l -print > "$dir/links"
if test -s "$dir/links"; then
    echo 'Unexpected symlink in the Docker context' >&2
    exit 1
fi
(cd "$output/context" && find . -type f -print) > "$dir/unsorted"
sort "$dir/unsorted" > "$dir/actual"
printf '%s\n' ./cmd/entities/main.go ./go.mod ./go.sum \
    ./internal/adapter/postgres/generated/table/example.go ./internal/domain/entity.go \
    ./migrations/202601010001_fixture.sql | sort > "$dir/expected"
diff -u "$dir/expected" "$dir/actual"
echo 'Docker context: allowed inputs present, canary files excluded'
