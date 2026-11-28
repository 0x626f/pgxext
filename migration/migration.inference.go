package migration

import (
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"fmt"
	"math/big"
	"net/netip"
	"reflect"
	"strings"
	"time"
)

// nullTypes maps the database/sql null wrappers, whose columns are nullable.
var nullTypes = map[reflect.Type]string{
	reflect.TypeFor[sql.NullString]():  "text",
	reflect.TypeFor[sql.NullBool]():    "boolean",
	reflect.TypeFor[sql.NullByte]():    "smallint",
	reflect.TypeFor[sql.NullInt16]():   "smallint",
	reflect.TypeFor[sql.NullInt32]():   "integer",
	reflect.TypeFor[sql.NullInt64]():   "bigint",
	reflect.TypeFor[sql.NullFloat64](): "double precision",
	reflect.TypeFor[sql.NullTime]():    "timestamp with time zone",
}

var valuerType = reflect.TypeFor[driver.Valuer]()

// knownTypes maps Go types that are not identified by their kind.
var knownTypes = map[reflect.Type]string{
	reflect.TypeFor[time.Time]():       "timestamp with time zone",
	reflect.TypeFor[time.Duration]():   "bigint",
	reflect.TypeFor[json.RawMessage](): "jsonb",
	reflect.TypeFor[big.Int]():         "numeric",
	reflect.TypeFor[netip.Addr]():      "inet",
	reflect.TypeFor[netip.Prefix]():    "cidr",
}

// namedTypes maps types of other modules by package path and name, so the
// package does not depend on them.
var namedTypes = map[string]string{
	"github.com/google/uuid.UUID":                "uuid",
	"github.com/jackc/pgx/v5/pgtype.UUID":        "uuid",
	"github.com/jackc/pgx/v5/pgtype.Text":        "text",
	"github.com/jackc/pgx/v5/pgtype.Bool":        "boolean",
	"github.com/jackc/pgx/v5/pgtype.Int2":        "smallint",
	"github.com/jackc/pgx/v5/pgtype.Int4":        "integer",
	"github.com/jackc/pgx/v5/pgtype.Int8":        "bigint",
	"github.com/jackc/pgx/v5/pgtype.Float8":      "double precision",
	"github.com/jackc/pgx/v5/pgtype.Float4":      "real",
	"github.com/jackc/pgx/v5/pgtype.Time":        "time without time zone",
	"github.com/google/uuid.NullUUID":            "uuid",
	"github.com/jackc/pgx/v5/pgtype.Numeric":     "numeric",
	"github.com/jackc/pgx/v5/pgtype.Date":        "date",
	"github.com/jackc/pgx/v5/pgtype.Timestamp":   "timestamp without time zone",
	"github.com/jackc/pgx/v5/pgtype.Timestamptz": "timestamp with time zone",
	"github.com/jackc/pgx/v5/pgtype.Interval":    "interval",
	"github.com/shopspring/decimal.Decimal":      "numeric",
}

// inferType returns the SQL type of a Go field type and whether the column is
// nullable by default: pointers, slices, maps and interfaces can hold nil, and
// pgtype values can be invalid.
func inferType(fieldType reflect.Type) (string, bool, error) {
	nullable := false
	switch fieldType.Kind() {
	case reflect.Pointer, reflect.Slice, reflect.Map, reflect.Interface:
		nullable = true
	}
	for fieldType.Kind() == reflect.Pointer {
		fieldType = fieldType.Elem()
	}
	// database/sql null wrappers, sql.Null[T], uuid.NullUUID and pgtype
	// values carry their own Valid flag for NULL.
	if sqlType, ok := nullTypes[fieldType]; ok {
		return sqlType, true, nil
	}
	if fieldType.PkgPath() == "database/sql" && strings.HasPrefix(fieldType.Name(), "Null[") {
		if value, ok := fieldType.FieldByName("V"); ok {
			sqlType, _, err := inferType(value.Type)
			return sqlType, true, err
		}
	}
	if fieldType.PkgPath() == "github.com/jackc/pgx/v5/pgtype" ||
		fieldType.PkgPath() == "github.com/google/uuid" && fieldType.Name() == "NullUUID" {
		nullable = true
	}
	sqlType, err := sqlTypeOf(fieldType)
	return sqlType, nullable, err
}

func sqlTypeOf(fieldType reflect.Type) (string, error) {
	if sqlType, ok := knownTypes[fieldType]; ok {
		return sqlType, nil
	}
	if sqlType, ok := namedTypes[fieldType.PkgPath()+"."+fieldType.Name()]; ok {
		return sqlType, nil
	}
	switch fieldType.Kind() {
	case reflect.String:
		return "text", nil
	case reflect.Bool:
		return "boolean", nil
	case reflect.Int8, reflect.Int16, reflect.Uint8:
		return "smallint", nil
	case reflect.Int32, reflect.Uint16:
		return "integer", nil
	case reflect.Int, reflect.Int64, reflect.Uint32:
		return "bigint", nil
	case reflect.Uint, reflect.Uint64:
		return "numeric(20,0)", nil
	case reflect.Float32:
		return "real", nil
	case reflect.Float64:
		return "double precision", nil
	case reflect.Slice:
		if fieldType.Elem().Kind() == reflect.Uint8 {
			return "bytea", nil
		}
		element, err := sqlTypeOf(fieldType.Elem())
		if err != nil {
			return "", err
		}
		return element + "[]", nil
	case reflect.Array:
		if fieldType.Elem().Kind() == reflect.Uint8 {
			return "bytea", nil
		}
	case reflect.Struct:
		// A struct that encodes itself for the driver is not JSON.
		if fieldType.Implements(valuerType) || reflect.PointerTo(fieldType).Implements(valuerType) {
			return "", fmt.Errorf("%w: %s implements driver.Valuer; set migrate:\"type:…\"", ErrUnsupportedType, fieldType)
		}
		return "jsonb", nil
	case reflect.Map:
		return "jsonb", nil
	}
	return "", fmt.Errorf("%w: %s; set migrate:\"type:…\"", ErrUnsupportedType, fieldType)
}
