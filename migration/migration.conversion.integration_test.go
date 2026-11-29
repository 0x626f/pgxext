package migration

import (
	"errors"
	"slices"
	"testing"

	"github.com/0x626f/pgxext"
	"github.com/0x626f/pgxext/repository"
)

const conversionTable = testSchema + ".conversions"

// conversionV1 is the starting shape every conversion test seeds.
type conversionV1 struct {
	repository.NoIndexes
	Code    string `db:"code" migrate:"type:varchar(10)"`
	Amount  string `db:"amount" migrate:"type:numeric(20,4)"`
	Counter string `db:"counter"`
}

func (conversionV1) Table() string  { return "conversions" }
func (conversionV1) Schema() string { return testSchema }

type conversionWidened struct {
	repository.NoIndexes
	Code    string `db:"code" migrate:"type:varchar(20)"`
	Amount  string `db:"amount" migrate:"type:numeric(24,6)"`
	Counter int32  `db:"counter"`
}

func (conversionWidened) Table() string  { return "conversions" }
func (conversionWidened) Schema() string { return testSchema }

type conversionShortSoft struct {
	repository.NoIndexes
	Code    string `db:"code" migrate:"type:varchar(3);soft"`
	Amount  string `db:"amount" migrate:"type:numeric(20,4)"`
	Counter string `db:"counter"`
}

func (conversionShortSoft) Table() string  { return "conversions" }
func (conversionShortSoft) Schema() string { return testSchema }

type conversionShortForce struct {
	repository.NoIndexes
	Code    string `db:"code" migrate:"type:varchar(3);force"`
	Amount  string `db:"amount" migrate:"type:numeric(20,2);force"`
	Counter string `db:"counter"`
}

func (conversionShortForce) Table() string  { return "conversions" }
func (conversionShortForce) Schema() string { return testSchema }

type conversionScaleSoft struct {
	repository.NoIndexes
	Code    string `db:"code" migrate:"type:varchar(10)"`
	Amount  string `db:"amount" migrate:"type:numeric(20,2)"`
	Counter string `db:"counter"`
}

func (conversionScaleSoft) Table() string  { return "conversions" }
func (conversionScaleSoft) Schema() string { return testSchema }

// seedConversions creates conversionV1 with one row that does not fit any
// narrower type.
func seedConversions(t *testing.T, ds *pgxext.DataSource, migrator *Migrator) {
	t.Helper()
	isolate(t, ds, testSchema)
	if err := migrator.Up(t.Context(), nil, conversionV1{}); err != nil {
		t.Fatalf("Up v1: %v", err)
	}
	requireSynchronized(t, migrator, conversionV1{})
	if _, err := ds.Exec(t.Context(), "INSERT INTO "+conversionTable+" VALUES ('abcdefgh', 123456.7891, '42')"); err != nil {
		t.Fatalf("seed: %v", err)
	}
}

func TestUpWidensTypesWithAssignmentCastsAndConvertsTextExplicitly(t *testing.T) {
	ds := integrationDS(t)
	migrator := NewMigrator(ds)
	seedConversions(t, ds, migrator)

	plan, err := migrator.PlanUp(t.Context(), nil, conversionWidened{})
	if err != nil {
		t.Fatalf("PlanUp: %v", err)
	}
	for _, want := range []string{
		"ALTER TABLE " + conversionTable + " ALTER COLUMN code TYPE varchar(20)",
		"ALTER TABLE " + conversionTable + " ALTER COLUMN amount TYPE numeric(24,6)",
		// text has no assignment cast to integer, so the explicit cast is used.
		"ALTER TABLE " + conversionTable + " ALTER COLUMN counter TYPE integer USING counter::integer",
	} {
		if !slices.Contains(plan.Statements(), want) {
			t.Fatalf("plan lacks %q:\n%s", want, plan)
		}
	}
	if err := migrator.Up(t.Context(), nil, conversionWidened{}); err != nil {
		t.Fatalf("Up: %v", err)
	}
	requireSynchronized(t, migrator, conversionWidened{})
	row, err := repository.NewRepository[conversionWidened](ds).Select().One(t.Context())
	if err != nil || row.Code != "abcdefgh" || row.Amount != "123456.789100" || row.Counter != 42 {
		t.Fatalf("row = %+v, %v", row, err)
	}
}

func TestUpRefusesLossyChangesUnlessForced(t *testing.T) {
	ds := integrationDS(t)
	migrator := NewMigrator(ds)
	seedConversions(t, ds, migrator)
	readRow := func() conversionV1 {
		t.Helper()
		row, err := repository.NewRepository[conversionV1](ds).Select().One(t.Context())
		if err != nil {
			t.Fatalf("select: %v", err)
		}
		return *row
	}

	for name, entity := range map[string]repository.IEntity{
		"shorter varchar": conversionShortSoft{},
		"smaller scale":   conversionScaleSoft{},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := migrator.PlanUp(t.Context(), nil, entity); !errors.Is(err, ErrLossyChange) {
				t.Fatalf("PlanUp err = %v, want ErrLossyChange", err)
			}
			if err := migrator.Up(t.Context(), nil, entity); !errors.Is(err, ErrLossyChange) {
				t.Fatalf("Up err = %v, want ErrLossyChange", err)
			}
			if row := readRow(); row.Code != "abcdefgh" || row.Amount != "123456.7891" {
				t.Fatalf("refused change altered the row: %+v", row)
			}
		})
	}

	if err := migrator.Up(t.Context(), nil, conversionShortForce{}); err != nil {
		t.Fatalf("forced Up: %v", err)
	}
	requireSynchronized(t, migrator, conversionShortForce{})
	// The pool cached the earlier SELECT with the old column types, which a
	// type change invalidates: reconnect, as a service must after migrating.
	ds.Pool.Reset()
	row, err := repository.NewRepository[conversionShortForce](ds).Select().One(t.Context())
	if err != nil || row.Code != "abc" || row.Amount != "123456.79" {
		t.Fatalf("forced row = %+v, %v; want truncated code and rounded amount", row, err)
	}
}
