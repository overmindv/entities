#!/bin/sh
# Запуск из любого каталога с JET_DATABASE_DSN выделенной мигрированной БД.
set -eu
cd "$(dirname "$0")/../.."
dir=$(mktemp -d "${TMPDIR:-/tmp}/entities-jet-guard.XXXXXXXX")
dir=$(cd "$dir" && pwd -P)
trap 'rm -rf "$dir"' EXIT
trap 'exit 1' HUP INT TERM

reject_output() {
    for action in jet-generate jet-check; do
        if JET_OUTPUT_DIR="$1" make "$action" >"$dir/guard.log" 2>&1; then
            echo "Jet accepted an unsafe output directory in $action" >&2
            exit 1
        fi
        grep -Fq "Unsafe Jet output directory" "$dir/guard.log"
    done
}

handwritten=$dir/handwritten
mkdir "$handwritten"
printf '%s\n' 'preserve handwritten file' >"$handwritten/.sentinel"
reject_output "$handwritten"
test "$(cat "$handwritten/.sentinel")" = 'preserve handwritten file'

generated=$dir/generated
mkdir "$generated"
JET_OUTPUT_DIR="$generated" make jet-generate
cp -R "$generated" "$dir/expected"

printf '%s\n' 'preserve mixed files' >"$generated/model/handwritten.go"
reject_output "$generated"
test "$(cat "$generated/model/handwritten.go")" = 'preserve mixed files'
rm "$generated/model/handwritten.go"
diff -ru "$dir/expected" "$generated"

ln -s "$generated" "$dir/symlink"
reject_output "$dir/symlink/"
reject_output "$dir/symlink/nested"
test -L "$dir/symlink"
test ! -e "$generated/nested"

mkdir "$dir/linked_package"
ln -s "$generated/model" "$dir/linked_package/model"
reject_output "$dir/linked_package"
test -L "$dir/linked_package/model"

linked_file=$dir/linked_file
cp -R "$generated" "$linked_file"
mv "$linked_file/model/universities.go" "$dir/universities.go"
ln -s "$dir/universities.go" "$linked_file/model/universities.go"
reject_output "$linked_file"
test -L "$linked_file/model/universities.go"
cmp "$dir/expected/model/universities.go" "$dir/universities.go"

JET_OUTPUT_DIR="$generated" make jet-generate
JET_OUTPUT_DIR="$generated" make jet-check
diff -ru "$dir/expected" "$generated"
