// Команда jetdb применяет миграции схемы к выделенной локальной БД.
package main

import (
	"context"
	"database/sql"
	"log"
	"os"

	_ "github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"
)

// Адрес соответствует compose.jet.yaml. JET_DATABASE_DSN используется только для чтения схемы.
const fixtureDSN = "postgres://entities_jet_test@127.0.0.1:55450/entities_jet_test?sslmode=disable"

func main() {
	db, err := sql.Open("pgx", fixtureDSN)
	if err != nil {
		log.Fatal(err)
	}
	defer func() { _ = db.Close() }()

	// Пилотный каталог нужен рабочим окружениям, но не генератору схемы.
	const seedCatalogVersion = 202609040001
	migrations, err := goose.NewProvider(goose.DialectPostgres, db, os.DirFS("migrations"),
		goose.WithExcludeVersions([]int64{seedCatalogVersion}))
	if err != nil {
		log.Fatal(err)
	}
	if _, err := migrations.Up(context.Background()); err != nil {
		log.Fatal(err)
	}
}
