// Package pgxext provides pgx/v5 helpers.
package pgxext

import (
	"errors"

	"github.com/jackc/pgx/v5"
)

// CollectOneRow scans one row into *T.
func CollectOneRow[T any](rows pgx.Rows) (*T, error) {
	result, err := pgx.CollectOneRow(rows, pgx.RowToAddrOfStructByName[T])

	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, nil
		}
		return nil, err
	}
	return result, nil
}

// CollectRows scans rows into []*T.
func CollectRows[T any](rows pgx.Rows) ([]*T, error) {
	result, err := pgx.CollectRows(rows, pgx.RowToAddrOfStructByName[T])

	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, nil
		}
		return nil, err
	}
	return result, nil
}
