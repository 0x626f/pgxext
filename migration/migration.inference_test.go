package migration

import (
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
)

type status string

// valuerStruct encodes itself for the driver, so it has no inferred type.
type valuerStruct struct{ value string }

func (valuer valuerStruct) Value() (driver.Value, error) { return valuer.value, nil }

func TestInferTypeMapsGoTypesAndNullability(t *testing.T) {
	for name, test := range map[string]struct {
		fieldType reflect.Type
		sqlType   string
		nullable  bool
	}{
		"string":        {reflect.TypeFor[string](), "text", false},
		"named string":  {reflect.TypeFor[status](), "text", false},
		"pointer":       {reflect.TypeFor[*int64](), "bigint", true},
		"int32":         {reflect.TypeFor[int32](), "integer", false},
		"uint64":        {reflect.TypeFor[uint64](), "numeric(20,0)", false},
		"float":         {reflect.TypeFor[float64](), "double precision", false},
		"time":          {reflect.TypeFor[time.Time](), "timestamp with time zone", false},
		"bytes":         {reflect.TypeFor[[]byte](), "bytea", true},
		"json":          {reflect.TypeFor[json.RawMessage](), "jsonb", true},
		"string slice":  {reflect.TypeFor[[]string](), "text[]", true},
		"map":           {reflect.TypeFor[map[string]any](), "jsonb", true},
		"struct":        {reflect.TypeFor[struct{ A int }](), "jsonb", false},
		"pgtype":        {reflect.TypeFor[pgtype.Timestamptz](), "timestamp with time zone", true},
		"pgtype uuid":   {reflect.TypeFor[pgtype.UUID](), "uuid", true},
		"pointer slice": {reflect.TypeFor[*[]int32](), "integer[]", true},
		"sql string":    {reflect.TypeFor[sql.NullString](), "text", true},
		"sql time":      {reflect.TypeFor[sql.NullTime](), "timestamp with time zone", true},
		"sql generic":   {reflect.TypeFor[sql.Null[int32]](), "integer", true},
		"pgtype float4": {reflect.TypeFor[pgtype.Float4](), "real", true},
	} {
		t.Run(name, func(t *testing.T) {
			sqlType, nullable, err := inferType(test.fieldType)
			if err != nil {
				t.Fatalf("inferType: %v", err)
			}
			if sqlType != test.sqlType || nullable != test.nullable {
				t.Fatalf("inferType = %q, %v; want %q, %v", sqlType, nullable, test.sqlType, test.nullable)
			}
		})
	}
	for name, fieldType := range map[string]reflect.Type{
		"chan":          reflect.TypeFor[chan int](),
		"valuer struct": reflect.TypeFor[valuerStruct](),
	} {
		if _, _, err := inferType(fieldType); !errors.Is(err, ErrUnsupportedType) {
			t.Fatalf("%s: err = %v, want ErrUnsupportedType", name, err)
		}
	}
}
