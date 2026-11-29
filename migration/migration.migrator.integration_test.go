package migration

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/0x626f/pgxext"
	"github.com/0x626f/pgxext/repository"
)

const testSchema = "pgxext_migration_test"

// accountV1 is the first shape of the accounts table.
type accountV1 struct {
	repository.NoIndexes
	ID        int64     `db:"id" migrate:"identity;pk"`
	Email     string    `db:"email" migrate:"unique"`
	Status    string    `db:"status" migrate:"type:account_status[ACTIVE,INACTIVE];default:'ACTIVE'"`
	Balance   int64     `db:"balance" migrate:"default:0;check:balance >= 0"`
	Nickname  *string   `db:"nickname"`
	Tags      []string  `db:"tags" migrate:"notnull;default:'{}'"`
	CreatedAt time.Time `db:"created_at" migrate:"default:now()"`
	Note      string    `db:"-"`
}

func (accountV1) Table() string  { return "accounts" }
func (accountV1) Schema() string { return testSchema }

// accountV2 renames email, drops nickname, retypes balance with a new check,
// appends an enum label, adds score and makes tags nullable.
type accountV2 struct {
	repository.NoIndexes
	ID        int64     `db:"id" migrate:"identity;pk"`
	Login     string    `db:"login" migrate:"unique;was:email"`
	Status    string    `db:"status" migrate:"type:account_status[ACTIVE,INACTIVE,BLOCKED];default:'ACTIVE'"`
	Balance   string    `db:"balance" migrate:"type:numeric(21,2);default:0;check:balance >= -100"`
	Score     int32     `db:"score" migrate:"default:7"`
	Tags      []string  `db:"tags"`
	CreatedAt time.Time `db:"created_at" migrate:"default:now()"`
}

func (accountV2) Table() string  { return "accounts" }
func (accountV2) Schema() string { return testSchema }

// accountV3 removes the INACTIVE label, which recreates the enum type.
type accountV3 struct {
	repository.NoIndexes
	ID        int64     `db:"id" migrate:"identity;pk"`
	Login     string    `db:"login" migrate:"unique"`
	Status    string    `db:"status" migrate:"type:account_status[ACTIVE,BLOCKED];default:'BLOCKED'"`
	Balance   string    `db:"balance" migrate:"type:numeric(21,2);default:0;check:balance >= -100"`
	Score     int32     `db:"score" migrate:"default:7"`
	Tags      []string  `db:"tags"`
	CreatedAt time.Time `db:"created_at" migrate:"default:now()"`
}

func (accountV3) Table() string  { return "accounts" }
func (accountV3) Schema() string { return testSchema }

// session references accounts; it is listed first to check that foreign
// keys do not depend on the entity order.
type session struct {
	repository.NoIndexes
	ID        string `db:"id" migrate:"type:uuid;pk;default:gen_random_uuid()"`
	AccountID int64  `db:"account_id" migrate:"references:pgxext_migration_test.accounts(id);on_delete:cascade"`
}

func (session) Table() string  { return "sessions" }
func (session) Schema() string { return testSchema }

// marker has no columns.
type marker struct {
	repository.NoIndexes
}

func (marker) Table() string  { return "markers" }
func (marker) Schema() string { return testSchema }

func requireSynchronized(t *testing.T, migrator *Migrator, entities ...repository.IEntity) {
	t.Helper()
	plan, err := migrator.PlanUp(t.Context(), nil, entities...)
	if err != nil {
		t.Fatalf("PlanUp: %v", err)
	}
	if !plan.Empty() {
		t.Fatalf("database differs from the entities after Up; plan:\n%s", plan)
	}
}

func queryValue[T any](t *testing.T, ds *pgxext.DataSource, sql string, args ...any) T {
	t.Helper()
	var value T
	row, err := ds.QueryRow(t.Context(), sql, args...)
	if err == nil {
		err = row.Scan(&value)
	}
	if err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
	return value
}

func TestUpCreatesTablesInAnyOrderAndIsIdempotent(t *testing.T) {
	ds := integrationDS(t)
	isolate(t, ds, testSchema)
	ctx := t.Context()
	migrator := NewMigrator(ds)

	if err := migrator.Up(ctx, nil, session{}, accountV1{}, marker{}); err != nil {
		t.Fatalf("Up: %v", err)
	}
	requireSynchronized(t, migrator, session{}, accountV1{}, marker{})

	accounts := repository.NewRepository[accountV1](ds)
	account, err := accounts.Insert().Set("email", "a@example.com").Returning().One(ctx)
	if err != nil {
		t.Fatalf("insert account: %v", err)
	}
	if account.ID == 0 || account.Status != "ACTIVE" || account.Balance != 0 || account.Tags == nil || account.CreatedAt.IsZero() {
		t.Fatalf("account defaults = %+v", account)
	}
	if _, err := accounts.Insert().Set("email", "b@example.com").Set("balance", -1).Execute(ctx); err == nil {
		t.Fatal("insert accepted a balance that violates the check")
	}
	if _, err := ds.Exec(ctx, "INSERT INTO "+testSchema+".sessions (account_id) VALUES ($1)", account.ID); err != nil {
		t.Fatalf("insert session: %v", err)
	}
	if _, err := accounts.Delete().Where("id", repository.Equals, account.ID).Execute(ctx); err != nil {
		t.Fatalf("delete account: %v", err)
	}
	if sessions := queryValue[int](t, ds, "SELECT count(*) FROM "+testSchema+".sessions"); sessions != 0 {
		t.Fatalf("sessions after cascade = %d, want 0", sessions)
	}
	if columns := queryValue[int](t, ds, "SELECT relnatts FROM pg_class WHERE oid = '"+testSchema+".markers'::regclass"); columns != 0 {
		t.Fatalf("markers has %d columns, want 0", columns)
	}
}

func TestUpSynchronizesAChangedEntityAndKeepsData(t *testing.T) {
	ds := integrationDS(t)
	isolate(t, ds, testSchema)
	ctx := t.Context()
	migrator := NewMigrator(ds)
	if err := migrator.Up(ctx, nil, accountV1{}, session{}); err != nil {
		t.Fatalf("Up v1: %v", err)
	}
	requireSynchronized(t, migrator, accountV1{}, session{})
	if _, err := ds.Exec(ctx, "INSERT INTO "+testSchema+".accounts (email, balance, nickname) VALUES ('kept@example.com', 5, 'nick')"); err != nil {
		t.Fatalf("seed: %v", err)
	}

	plan, err := migrator.PlanUp(ctx, nil, accountV2{}, session{})
	if err != nil {
		t.Fatalf("PlanUp v2: %v", err)
	}
	for _, want := range []string{
		"ALTER TABLE " + testSchema + ".accounts DROP CONSTRAINT accounts_email_key",
		"ALTER TABLE " + testSchema + ".accounts RENAME COLUMN email TO login",
		"ALTER TYPE " + testSchema + ".account_status ADD VALUE IF NOT EXISTS 'BLOCKED' AFTER 'INACTIVE'",
		"ALTER TABLE " + testSchema + ".accounts DROP COLUMN nickname",
		"ALTER TABLE " + testSchema + ".accounts ADD COLUMN score integer NOT NULL DEFAULT 7",
		"ALTER TABLE " + testSchema + ".accounts ALTER COLUMN tags DROP NOT NULL",
		"ALTER TABLE " + testSchema + ".accounts ADD CONSTRAINT accounts_login_key UNIQUE (login)",
	} {
		if !slices.Contains(plan.Statements(), want) {
			t.Fatalf("plan lacks %q:\n%s", want, plan)
		}
	}

	if err := migrator.Up(ctx, nil, accountV2{}, session{}); err != nil {
		t.Fatalf("Up v2: %v", err)
	}
	requireSynchronized(t, migrator, accountV2{}, session{})
	kept, err := repository.NewRepository[accountV2](ds).Select().One(ctx)
	if err != nil {
		t.Fatalf("select v2: %v", err)
	}
	if kept.Login != "kept@example.com" || kept.Balance != "5.00" || kept.Score != 7 {
		t.Fatalf("kept = %+v, want the renamed login, a numeric balance and the score default", kept)
	}
	if _, err := ds.Exec(ctx, "UPDATE "+testSchema+".accounts SET status = 'BLOCKED', balance = -50"); err != nil {
		t.Fatalf("new label and check: %v", err)
	}
}

func TestUpRecreatesAnEnumWhoseLabelsWereRemoved(t *testing.T) {
	ds := integrationDS(t)
	isolate(t, ds, testSchema)
	ctx := t.Context()
	migrator := NewMigrator(ds, WithStrictTypes())
	if err := migrator.Up(ctx, nil, accountV2{}); err != nil {
		t.Fatalf("Up v2: %v", err)
	}
	requireSynchronized(t, migrator, accountV2{})
	if _, err := ds.Exec(ctx, "INSERT INTO "+testSchema+".accounts (login, status) VALUES ('a', 'BLOCKED')"); err != nil {
		t.Fatalf("seed: %v", err)
	}

	plan, err := migrator.PlanUp(ctx, nil, accountV3{})
	if err != nil {
		t.Fatalf("PlanUp v3: %v", err)
	}
	if want := "ALTER TYPE " + testSchema + ".account_status RENAME TO account_status_replaced"; !slices.Contains(plan.Statements(), want) {
		t.Fatalf("plan lacks %q:\n%s", want, plan)
	}
	if err := migrator.Up(ctx, nil, accountV3{}); err != nil {
		t.Fatalf("Up v3: %v", err)
	}
	requireSynchronized(t, migrator, accountV3{})
	labels := queryValue[[]string](t, ds, "SELECT array_agg(enumlabel ORDER BY enumsortorder) FROM pg_enum WHERE enumtypid = '"+testSchema+".account_status'::regtype")
	if !slices.Equal(labels, []string{"ACTIVE", "BLOCKED"}) {
		t.Fatalf("labels = %v, want [ACTIVE BLOCKED]", labels)
	}
	if replaced := queryValue[bool](t, ds, "SELECT to_regtype('"+testSchema+".account_status_replaced') IS NOT NULL"); replaced {
		t.Fatal("the replaced enum type was not dropped")
	}
	if status := queryValue[string](t, ds, "SELECT status::text FROM "+testSchema+".accounts"); status != "BLOCKED" {
		t.Fatalf("status = %q, want BLOCKED", status)
	}
}

func TestPlansDoNotChangeTheDatabaseAndDownDropsTablesAndEnums(t *testing.T) {
	ds := integrationDS(t)
	isolate(t, ds, testSchema)
	ctx := t.Context()
	file := filepath.Join(t.TempDir(), "up.sql")
	migrator := NewMigrator(ds, WithSQLFile(file))

	plan, err := migrator.PlanUp(ctx, nil, accountV1{}, session{})
	if err != nil {
		t.Fatalf("PlanUp: %v", err)
	}
	if plan.Empty() || !strings.HasPrefix(plan.Statements()[0], "CREATE SCHEMA "+testSchema) {
		t.Fatalf("plan:\n%s", plan)
	}
	if exists := queryValue[bool](t, ds, "SELECT EXISTS(SELECT 1 FROM pg_namespace WHERE nspname = $1)", testSchema); exists {
		t.Fatal("PlanUp created the schema")
	}

	if err := migrator.Up(ctx, nil, accountV1{}, session{}); err != nil {
		t.Fatalf("Up: %v", err)
	}
	requireSynchronized(t, migrator, accountV1{}, session{})
	written, err := os.ReadFile(file)
	if err != nil {
		t.Fatalf("read SQL file: %v", err)
	}
	if string(written) != plan.String() {
		t.Fatalf("SQL file:\n%s\nwant the plan:\n%s", written, plan)
	}

	down, err := migrator.PlanDown(ctx, nil, accountV1{}, session{})
	if err != nil {
		t.Fatalf("PlanDown: %v", err)
	}
	want := []string{
		"ALTER TABLE " + testSchema + ".sessions DROP CONSTRAINT sessions_account_id_fkey",
		"DROP TABLE " + testSchema + ".sessions",
		"DROP TABLE " + testSchema + ".accounts",
		"DROP TYPE " + testSchema + ".account_status",
	}
	if !slices.Equal(down.Statements(), want) {
		t.Fatalf("down plan = %q, want %q", down.Statements(), want)
	}
	if err := migrator.Down(context.Background(), nil, accountV1{}, session{}); err != nil {
		t.Fatalf("Down: %v", err)
	}
	if exists := queryValue[bool](t, ds, "SELECT to_regclass('"+testSchema+".accounts') IS NOT NULL OR to_regtype('"+testSchema+".account_status') IS NOT NULL"); exists {
		t.Fatal("Down left the table or the enum type")
	}
	if again, err := migrator.PlanDown(ctx, nil, accountV1{}, session{}); err != nil || !again.Empty() {
		t.Fatalf("second PlanDown = %v, %v; want empty", again, err)
	}
}

// exec runs setup SQL that is not under test.
func exec(t *testing.T, ds *pgxext.DataSource, sql string) {
	t.Helper()
	if _, err := ds.Exec(t.Context(), sql); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
}

// upTo runs Up with entities and checks that the database then matches them.
func upTo(t *testing.T, migrator *Migrator, entities ...repository.IEntity) {
	t.Helper()
	if err := migrator.Up(t.Context(), nil, entities...); err != nil {
		t.Fatalf("Up: %v", err)
	}
	requireSynchronized(t, migrator, entities...)
}

type flagsV1 struct {
	repository.NoIndexes
	Flag int32 `db:"flag"`
}

func (flagsV1) Table() string  { return "flags" }
func (flagsV1) Schema() string { return testSchema }

type flagsBoolean struct {
	repository.NoIndexes
	Flag bool `db:"flag"`
}

func (flagsBoolean) Table() string  { return "flags" }
func (flagsBoolean) Schema() string { return testSchema }

type flagsForced struct {
	repository.NoIndexes
	Flag bool `db:"flag" migrate:"force"`
}

func (flagsForced) Table() string  { return "flags" }
func (flagsForced) Schema() string { return testSchema }

func TestUpRefusesExplicitCastsFromNonStringTypesUnlessForced(t *testing.T) {
	ds := integrationDS(t)
	isolate(t, ds, testSchema)
	migrator := NewMigrator(ds)
	upTo(t, migrator, flagsV1{})
	exec(t, ds, "INSERT INTO "+testSchema+".flags VALUES (5)")

	if err := migrator.Up(t.Context(), nil, flagsBoolean{}); !errors.Is(err, ErrLossyChange) {
		t.Fatalf("integer to boolean: err = %v, want ErrLossyChange", err)
	}
	if flag := queryValue[int32](t, ds, "SELECT flag FROM "+testSchema+".flags"); flag != 5 {
		t.Fatalf("refused change altered the value to %d", flag)
	}
	upTo(t, migrator, flagsForced{})
	ds.Pool.Reset() // the earlier SELECT was prepared for the integer column
	if flag := queryValue[bool](t, ds, "SELECT flag FROM "+testSchema+".flags"); !flag {
		t.Fatal("forced integer to boolean did not convert 5 to true")
	}
}

type keyedV1 struct {
	repository.NoIndexes
	A int64 `db:"a" migrate:"pk"`
	B int64 `db:"b"`
}

func (keyedV1) Table() string  { return "keyed" }
func (keyedV1) Schema() string { return testSchema }

// keyedV2 moves the primary key to b and makes a nullable.
type keyedV2 struct {
	repository.NoIndexes
	A *int64 `db:"a"`
	B int64  `db:"b" migrate:"pk"`
}

func (keyedV2) Table() string  { return "keyed" }
func (keyedV2) Schema() string { return testSchema }

type codedV1 struct {
	repository.NoIndexes
	Code string `db:"code" migrate:"check:length(code) = 3"`
}

func (codedV1) Table() string  { return "coded" }
func (codedV1) Schema() string { return testSchema }

// codedV2 retypes code with a check that only applies to the new type.
type codedV2 struct {
	repository.NoIndexes
	Code int32 `db:"code" migrate:"check:code > 0"`
}

func (codedV2) Table() string  { return "coded" }
func (codedV2) Schema() string { return testSchema }

type gradedV1 struct {
	repository.NoIndexes
	Grade string `db:"grade" migrate:"type:grade[A,B,C];check:grade <> 'B'"`
}

func (gradedV1) Table() string  { return "graded" }
func (gradedV1) Schema() string { return testSchema }

// gradedV2 removes a label, which recreates the type under the check.
type gradedV2 struct {
	repository.NoIndexes
	Grade string `db:"grade" migrate:"type:grade[A,B];check:grade <> 'B'"`
}

func (gradedV2) Table() string  { return "graded" }
func (gradedV2) Schema() string { return testSchema }

func TestUpReleasesConstraintsBeforeChangingTheirColumns(t *testing.T) {
	ds := integrationDS(t)
	isolate(t, ds, testSchema)
	migrator := NewMigrator(ds)
	upTo(t, migrator, keyedV1{}, codedV1{}, gradedV1{})
	exec(t, ds, "INSERT INTO "+testSchema+".keyed VALUES (1, 2)")
	exec(t, ds, "INSERT INTO "+testSchema+".coded VALUES ('123')")
	exec(t, ds, "INSERT INTO "+testSchema+".graded VALUES ('A')")

	upTo(t, migrator, keyedV2{}, codedV2{}, gradedV2{})
	if code := queryValue[int32](t, ds, "SELECT code FROM "+testSchema+".coded"); code != 123 {
		t.Fatalf("code = %d, want 123", code)
	}
	if grade := queryValue[string](t, ds, "SELECT grade::text FROM "+testSchema+".graded"); grade != "A" {
		t.Fatalf("grade = %q, want A", grade)
	}
	if key := queryValue[string](t, ds, "SELECT pg_get_constraintdef(oid) FROM pg_constraint WHERE conname = 'keyed_pkey' AND connamespace = '"+testSchema+"'::regnamespace"); key != "PRIMARY KEY (b)" {
		t.Fatalf("primary key = %q, want PRIMARY KEY (b)", key)
	}
}

type parentV1 struct {
	repository.NoIndexes
	Code string `db:"code" migrate:"type:varchar(10);unique"`
}

func (parentV1) Table() string  { return "parents" }
func (parentV1) Schema() string { return testSchema }

type childV1 struct {
	repository.NoIndexes
	Code string `db:"code" migrate:"type:varchar(10);references:parents(code)"`
}

func (childV1) Table() string  { return "children" }
func (childV1) Schema() string { return testSchema }

// parentV2 and childV2 remove the unique key and the foreign key on it.
type parentV2 struct {
	repository.NoIndexes
	Code string `db:"code" migrate:"type:varchar(10)"`
}

func (parentV2) Table() string  { return "parents" }
func (parentV2) Schema() string { return testSchema }

type childV2 struct {
	repository.NoIndexes
	Code string `db:"code" migrate:"type:varchar(10)"`
}

func (childV2) Table() string  { return "children" }
func (childV2) Schema() string { return testSchema }

// parentV3 widens the code that a table outside the run references.
type parentV3 struct {
	repository.NoIndexes
	Code string `db:"code" migrate:"type:varchar(20);unique"`
}

func (parentV3) Table() string  { return "parents" }
func (parentV3) Schema() string { return testSchema }

func TestUpDropsDependentConstraintsAcrossTablesInAnyOrder(t *testing.T) {
	ds := integrationDS(t)
	isolate(t, ds, testSchema)
	migrator := NewMigrator(ds)
	upTo(t, migrator, parentV1{}, childV1{})
	// The parent comes first, so its unique key would go before the child's
	// foreign key without the cross-table release.
	upTo(t, migrator, parentV2{}, childV2{})
}

func TestUpRestoresForeignKeysOfTablesOutsideTheRun(t *testing.T) {
	ds := integrationDS(t)
	isolate(t, ds, testSchema)
	migrator := NewMigrator(ds)
	upTo(t, migrator, parentV1{})
	exec(t, ds, "CREATE TABLE "+testSchema+".outsiders (code varchar(10) CONSTRAINT outsiders_code_fkey REFERENCES "+testSchema+".parents(code))")
	exec(t, ds, "INSERT INTO "+testSchema+".parents VALUES ('a')")
	exec(t, ds, "INSERT INTO "+testSchema+".outsiders VALUES ('a')")

	upTo(t, migrator, parentV3{})
	if count := queryValue[int](t, ds, "SELECT count(*) FROM pg_constraint WHERE conname = 'outsiders_code_fkey'"); count != 1 {
		t.Fatalf("outsiders_code_fkey count = %d, want the restored key", count)
	}
	if _, err := ds.Exec(t.Context(), "INSERT INTO "+testSchema+".outsiders VALUES ('missing')"); err == nil {
		t.Fatal("the restored foreign key does not enforce")
	}
}

func TestDownDropsTablesThatReferenceEachOtherInAnyOrder(t *testing.T) {
	ds := integrationDS(t)
	isolate(t, ds, testSchema)
	migrator := NewMigrator(ds)
	upTo(t, migrator, parentV1{}, childV1{})
	// Reverse order would drop children first; pass the parent last to make
	// Down drop the parent first.
	if err := migrator.Down(t.Context(), nil, childV1{}, parentV1{}); err != nil {
		t.Fatalf("Down: %v", err)
	}
}

type levelV1 struct {
	repository.NoIndexes
	Level string `db:"level" migrate:"type:level[LOW,HIGH];default:'LOW'"`
}

func (levelV1) Table() string  { return "levels" }
func (levelV1) Schema() string { return testSchema }

// levelV2 adds a label and uses it as the default in the same run.
type levelV2 struct {
	repository.NoIndexes
	Level string `db:"level" migrate:"type:level[LOW,HIGH,TOP];default:'TOP'"`
}

func (levelV2) Table() string  { return "levels" }
func (levelV2) Schema() string { return testSchema }

func TestUpUsesALabelItAddsInTheSameRun(t *testing.T) {
	ds := integrationDS(t)
	isolate(t, ds, testSchema)
	migrator := NewMigrator(ds)
	upTo(t, migrator, levelV1{})
	exec(t, ds, "INSERT INTO "+testSchema+".levels VALUES ('HIGH')")
	upTo(t, migrator, levelV2{})
	exec(t, ds, "INSERT INTO "+testSchema+".levels DEFAULT VALUES")
	if count := queryValue[int](t, ds, "SELECT count(*) FROM "+testSchema+".levels WHERE level::text IN ('HIGH', 'TOP')"); count != 2 {
		t.Fatalf("rows with HIGH or TOP = %d, want 2", count)
	}
}

type sequencedV1 struct {
	repository.NoIndexes
	ID     *int64 `db:"id"`
	Serial int64  `db:"serial" migrate:"default:nextval('pgxext_migration_test.serials')"`
}

func (sequencedV1) Table() string  { return "sequenced" }
func (sequencedV1) Schema() string { return testSchema }

// sequencedV2 makes a nullable column and a defaulted column identities.
type sequencedV2 struct {
	repository.NoIndexes
	ID     int64 `db:"id" migrate:"identity"`
	Serial int64 `db:"serial" migrate:"identity"`
}

func (sequencedV2) Table() string  { return "sequenced" }
func (sequencedV2) Schema() string { return testSchema }

func TestUpAddsIdentityToNullableAndDefaultedColumns(t *testing.T) {
	ds := integrationDS(t)
	isolate(t, ds, testSchema)
	migrator := NewMigrator(ds)
	exec(t, ds, "CREATE SCHEMA "+testSchema)
	exec(t, ds, "CREATE SEQUENCE "+testSchema+".serials")
	upTo(t, migrator, sequencedV1{})
	exec(t, ds, "INSERT INTO "+testSchema+".sequenced (id) VALUES (1)")
	upTo(t, migrator, sequencedV2{})
	upTo(t, migrator, sequencedV1{})
}

type legacy struct {
	repository.NoIndexes
	Name string `db:"name"`
}

func (legacy) Table() string  { return "legacy" }
func (legacy) Schema() string { return testSchema }

func TestUpQuotesNamesReadFromTheCatalog(t *testing.T) {
	ds := integrationDS(t)
	isolate(t, ds, testSchema)
	migrator := NewMigrator(ds)
	exec(t, ds, "CREATE SCHEMA "+testSchema)
	exec(t, ds, `CREATE TABLE `+testSchema+`.legacy (name text NOT NULL, "Name" text, "LegacyCol" integer, CONSTRAINT "CK_Legacy" CHECK (length(name) > 0))`)
	exec(t, ds, `INSERT INTO `+testSchema+`.legacy VALUES ('kept', 'legacy', 1)`)

	upTo(t, migrator, legacy{})
	if name := queryValue[string](t, ds, "SELECT name FROM "+testSchema+".legacy"); name != "kept" {
		t.Fatalf("name = %q, want the declared column kept", name)
	}
	columns := queryValue[[]string](t, ds, "SELECT array_agg(attname::text ORDER BY attnum) FROM pg_attribute WHERE attrelid = '"+testSchema+".legacy'::regclass AND attnum > 0 AND NOT attisdropped")
	if !slices.Equal(columns, []string{"name"}) {
		t.Fatalf("columns = %v, want [name]", columns)
	}
}

type orderEntity struct {
	repository.NoIndexes
	User int64  `db:"user" migrate:"pk"`
	Time string `db:"time" migrate:"unique"`
}

func (orderEntity) Table() string  { return "order" }
func (orderEntity) Schema() string { return testSchema }

type groupEntity struct {
	repository.NoIndexes
	Order int64 `db:"order" migrate:"references:order(user)"`
}

func (groupEntity) Table() string  { return "group" }
func (groupEntity) Schema() string { return testSchema }

func TestUpQuotesKeywordNames(t *testing.T) {
	ds := integrationDS(t)
	isolate(t, ds, testSchema)
	migrator := NewMigrator(ds)
	upTo(t, migrator, groupEntity{}, orderEntity{})
	exec(t, ds, `INSERT INTO `+testSchema+`."order" ("user", "time") VALUES (1, 'noon')`)
	exec(t, ds, `INSERT INTO `+testSchema+`."group" ("order") VALUES (1)`)
	if _, err := ds.Exec(t.Context(), `INSERT INTO `+testSchema+`."group" ("order") VALUES (2)`); err == nil {
		t.Fatal("the foreign key between keyword-named tables does not enforce")
	}
}

type keyParentV1 struct {
	repository.NoIndexes
	ID   int64  `db:"id" migrate:"pk"`
	UUID string `db:"uuid"`
}

func (keyParentV1) Table() string  { return "key_parents" }
func (keyParentV1) Schema() string { return testSchema }

// keyParentV2 moves the primary key to uuid while id stays unique.
type keyParentV2 struct {
	repository.NoIndexes
	ID   int64  `db:"id" migrate:"unique"`
	UUID string `db:"uuid" migrate:"pk"`
}

func (keyParentV2) Table() string  { return "key_parents" }
func (keyParentV2) Schema() string { return testSchema }

type keyChild struct {
	repository.NoIndexes
	ParentID int64 `db:"parent_id" migrate:"references:key_parents(id)"`
}

func (keyChild) Table() string  { return "key_children" }
func (keyChild) Schema() string { return testSchema }

func TestUpReleasesForeignKeysThatDependOnAReleasedKey(t *testing.T) {
	ds := integrationDS(t)
	isolate(t, ds, testSchema)
	migrator := NewMigrator(ds)
	upTo(t, migrator, keyParentV1{}, keyChild{})
	exec(t, ds, "INSERT INTO "+testSchema+".key_parents VALUES (1, 'a')")
	exec(t, ds, "INSERT INTO "+testSchema+".key_children VALUES (1)")
	upTo(t, migrator, keyParentV2{}, keyChild{})
	if _, err := ds.Exec(t.Context(), "INSERT INTO "+testSchema+".key_children VALUES (2)"); err == nil {
		t.Fatal("the re-added foreign key does not enforce")
	}
}

type renamedKeyV1 struct {
	repository.NoIndexes
	ID int64 `db:"id" migrate:"pk"`
}

func (renamedKeyV1) Table() string  { return "renamed_keys" }
func (renamedKeyV1) Schema() string { return testSchema }

type renamedKeyV2 struct {
	repository.NoIndexes
	Key int64 `db:"key" migrate:"pk;was:id"`
}

func (renamedKeyV2) Table() string  { return "renamed_keys" }
func (renamedKeyV2) Schema() string { return testSchema }

func TestUpKeepsKeysWhenOnlyAColumnIsRenamed(t *testing.T) {
	ds := integrationDS(t)
	isolate(t, ds, testSchema)
	migrator := NewMigrator(ds)
	upTo(t, migrator, renamedKeyV1{})
	exec(t, ds, "CREATE TABLE "+testSchema+".outside_keys (id bigint REFERENCES "+testSchema+".renamed_keys(id))")

	plan, err := migrator.PlanUp(t.Context(), nil, renamedKeyV2{})
	if err != nil {
		t.Fatalf("PlanUp: %v", err)
	}
	if want := []string{"ALTER TABLE " + testSchema + ".renamed_keys RENAME COLUMN id TO key"}; !slices.Equal(plan.Statements(), want) {
		t.Fatalf("plan = %q, want only the rename", plan.Statements())
	}
	upTo(t, migrator, renamedKeyV2{})
}

type outsideParentV1 struct {
	repository.NoIndexes
	Code string `db:"code" migrate:"type:varchar(10);unique"`
}

func (outsideParentV1) Table() string  { return "outside_parents" }
func (outsideParentV1) Schema() string { return testSchema }

// outsideParentV2 renames and widens the column an outside key references.
type outsideParentV2 struct {
	repository.NoIndexes
	Login string `db:"login" migrate:"type:varchar(20);unique;was:code"`
}

func (outsideParentV2) Table() string  { return "outside_parents" }
func (outsideParentV2) Schema() string { return testSchema }

func TestUpRestoresOutsideForeignKeysOnRenamedColumns(t *testing.T) {
	ds := integrationDS(t)
	isolate(t, ds, testSchema)
	migrator := NewMigrator(ds)
	upTo(t, migrator, outsideParentV1{})
	exec(t, ds, `CREATE TABLE `+testSchema+`.outside_children (code varchar(10) CONSTRAINT "FK_Outside" REFERENCES `+testSchema+`.outside_parents(code))`)
	exec(t, ds, "INSERT INTO "+testSchema+".outside_parents VALUES ('a')")
	exec(t, ds, "INSERT INTO "+testSchema+".outside_children VALUES ('a')")

	upTo(t, migrator, outsideParentV2{})
	definition := queryValue[string](t, ds, `SELECT pg_get_constraintdef(oid) FROM pg_constraint WHERE conname = 'FK_Outside'`)
	if want := "FOREIGN KEY (code) REFERENCES " + testSchema + ".outside_parents(login)"; definition != want {
		t.Fatalf("restored key = %q, want %q", definition, want)
	}
}

type counterV1 struct {
	repository.NoIndexes
	N int64 `db:"n" migrate:"pk"`
}

func (counterV1) Table() string  { return "counters" }
func (counterV1) Schema() string { return testSchema }

type counterV2 struct {
	repository.NoIndexes
	N int64 `db:"n" migrate:"pk;identity"`
}

func (counterV2) Table() string  { return "counters" }
func (counterV2) Schema() string { return testSchema }

func TestUpAdvancesANewIdentityPastStoredValues(t *testing.T) {
	ds := integrationDS(t)
	isolate(t, ds, testSchema)
	migrator := NewMigrator(ds)
	upTo(t, migrator, counterV1{})
	exec(t, ds, "INSERT INTO "+testSchema+".counters VALUES (1), (2)")
	upTo(t, migrator, counterV2{})
	if next := queryValue[int64](t, ds, "INSERT INTO "+testSchema+".counters DEFAULT VALUES RETURNING n"); next != 3 {
		t.Fatalf("next identity = %d, want 3", next)
	}
}

type tierV1 struct {
	repository.NoIndexes
	Tier  string   `db:"tier" migrate:"type:tier[A,B,C]"`
	Tiers []string `db:"tiers" migrate:"type:pgxext_migration_test.tier[]"`
	Other *string  `db:"other" migrate:"type:pgxext_migration_test.tier"`
}

func (tierV1) Table() string  { return "tiers" }
func (tierV1) Schema() string { return testSchema }

// tierV2 removes C, which recreates the type under every column that uses it.
type tierV2 struct {
	repository.NoIndexes
	Tier  string   `db:"tier" migrate:"type:tier[A,B]"`
	Tiers []string `db:"tiers" migrate:"type:pgxext_migration_test.tier[]"`
	Other *string  `db:"other" migrate:"type:pgxext_migration_test.tier"`
}

func (tierV2) Table() string  { return "tiers" }
func (tierV2) Schema() string { return testSchema }

func TestUpRecreatesAnEnumUnderArrayAndTypedColumns(t *testing.T) {
	ds := integrationDS(t)
	isolate(t, ds, testSchema)
	migrator := NewMigrator(ds, WithStrictTypes())
	upTo(t, migrator, tierV1{})
	exec(t, ds, "INSERT INTO "+testSchema+".tiers VALUES ('A', '{A,B}', 'B')")
	upTo(t, migrator, tierV2{})
	if tiers := queryValue[string](t, ds, "SELECT tiers::text FROM "+testSchema+".tiers"); tiers != "{A,B}" {
		t.Fatalf("tiers = %q, want {A,B}", tiers)
	}
}

func TestUpRefusesRecreatingAnEnumUsedOutsideTheRun(t *testing.T) {
	ds := integrationDS(t)
	isolate(t, ds, testSchema)
	migrator := NewMigrator(ds, WithStrictTypes())
	upTo(t, migrator, tierV1{})
	exec(t, ds, "CREATE TABLE "+testSchema+".outside_tiers (tier "+testSchema+".tier)")
	if err := migrator.Up(t.Context(), nil, tierV2{}); !errors.Is(err, ErrEnumInUse) {
		t.Fatalf("Up err = %v, want ErrEnumInUse", err)
	}
	labels := queryValue[[]string](t, ds, "SELECT array_agg(enumlabel ORDER BY enumsortorder) FROM pg_enum WHERE enumtypid = '"+testSchema+".tier'::regtype")
	if !slices.Equal(labels, []string{"A", "B", "C"}) {
		t.Fatalf("labels = %v, want them unchanged", labels)
	}
}

type noteV1 struct {
	repository.NoIndexes
	Level string `db:"level"`
}

func (noteV1) Table() string  { return "notes" }
func (noteV1) Schema() string { return testSchema }

// noteV2 converts text holding a label that the same run adds.
type noteV2 struct {
	repository.NoIndexes
	Level string `db:"level" migrate:"type:level[LOW,HIGH,TOP]"`
}

func (noteV2) Table() string  { return "notes" }
func (noteV2) Schema() string { return testSchema }

type levelV3 struct {
	repository.NoIndexes
	Level string `db:"level" migrate:"type:level[LOW,HIGH,TOP]"`
}

func (levelV3) Table() string  { return "levels" }
func (levelV3) Schema() string { return testSchema }

func TestUpRecreatesAnEnumWhenConvertedDataUsesANewLabel(t *testing.T) {
	ds := integrationDS(t)
	isolate(t, ds, testSchema)
	migrator := NewMigrator(ds)
	upTo(t, migrator, levelV1{}, noteV1{})
	exec(t, ds, "INSERT INTO "+testSchema+".notes VALUES ('TOP')")
	upTo(t, migrator, levelV3{}, noteV2{})
	if level := queryValue[string](t, ds, "SELECT level::text FROM "+testSchema+".notes"); level != "TOP" {
		t.Fatalf("level = %q, want TOP", level)
	}
}
