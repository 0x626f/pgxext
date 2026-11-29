package pgxext

import (
	"errors"

	"github.com/jackc/pgx/v5/pgconn"
)

// IsPostgresError unwraps a PostgreSQL server error.
func IsPostgresError(err error) (*pgconn.PgError, bool) {
	if dbError, ok := errors.AsType[*pgconn.PgError](err); ok {
		return dbError, true
	}
	return nil, false
}
