// Пакет postgres передаёт параметризованные Jet statements в pgx.
package postgres

import (
	"context"

	pg "github.com/go-jet/jet/v2/postgres"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

type RowQuerier interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}

func QueryRow(ctx context.Context, db RowQuerier, statement pg.Statement) pgx.Row {
	sql, args := statement.Sql()

	return db.QueryRow(ctx, sql, args...)
}

func Query(ctx context.Context, db interface {
	Query(context.Context, string, ...any) (pgx.Rows, error)
}, statement pg.Statement) (pgx.Rows, error) {
	sql, args := statement.Sql()

	return db.Query(ctx, sql, args...)
}

func Exec(ctx context.Context, db interface {
	Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
}, statement pg.Statement) (pgconn.CommandTag, error) {
	sql, args := statement.Sql()

	return db.Exec(ctx, sql, args...)
}

// Param сохраняет значение параметром pgx, в том числе для массивов и nullable UUID.
func Param(value any) pg.Expression {
	return pg.Raw("#value", pg.RawArgs{"#value": value})
}

func UUID(value any) pg.StringExpression {
	return pg.CAST(Param(value)).AS_UUID()
}

// StatementTime сохраняет единое время PostgreSQL для всех строк запроса.
func StatementTime() pg.TimestampzExpression {
	return pg.TimestampzExp(pg.Func("statement_timestamp"))
}
