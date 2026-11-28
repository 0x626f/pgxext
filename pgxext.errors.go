package pgxext

import (
	"errors"

	"github.com/jackc/pgx/v5/pgconn"
)

// IsPostgresError unwraps a PostgreSQL server error.
func IsPostgresError(err error) (*pgconn.PgError, bool) {
	var dbError *pgconn.PgError
	if errors.As(err, &dbError) {
		return dbError, true
	}
	return nil, false
}
