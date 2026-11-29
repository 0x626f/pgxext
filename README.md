<div align="center">
    <pre style="background: none;">
 ███████████    █████████  █████ █████    ██████████ █████ █████ ███████████
░░███░░░░░███  ███░░░░░███░░███ ░░███    ░░███░░░░░█░░███ ░░███ ░█░░░███░░░█
 ░███    ░███ ███     ░░░  ░░███ ███      ░███  █ ░  ░░███ ███  ░   ░███  ░
 ░██████████ ░███           ░░█████       ░██████     ░░█████       ░███
 ░███░░░░░░  ░███    █████   ███░███      ░███░░█      ███░███      ░███
 ░███        ░░███  ░░███   ███ ░░███     ░███ ░   █  ███ ░░███     ░███
 █████        ░░█████████  █████ █████    ██████████ █████ █████    █████
░░░░░          ░░░░░░░░░  ░░░░░ ░░░░░    ░░░░░░░░░░ ░░░░░ ░░░░░    ░░░░░
    </pre>
</div>

<div align="center">
    <h3>A thin pgx/v5 connection-pool wrapper with migrations and a generic query builder.</h3>
</div>

---

## Overview

`pgxext` wraps `pgxpool` to provide:

- **Config** — fluent builder for connection settings, TLS, pool parameters, and runtime params.
- **DataSource** — a `*pgxpool.Pool` wrapper exposing `Query`, `Exec`, `QueryRow`, transactions, and batch operations.
- **Migration** — synchronizes tables with entity structs: creates, alters and drops tables, columns, enum types and constraints.
- **Repository** — generic, type-safe query builder (SELECT / INSERT / UPDATE / DELETE) with JOIN and COUNT support, SQL expressions and per-call transactions.
- **Notification** — trigger builder and LISTEN consumer for JSON PostgreSQL notifications.
- **Functional** — builders for PostgreSQL views, materialized views, and functions.
- **TimescaleDB** — safe hypertable, frame/gapfill, continuous-aggregate, policy, and metadata primitives.

**AI agents** using this module from another project: read
[`ai/skills/pgxext/SKILL.md`](ai/skills/pgxext/SKILL.md), the usage rules and
pitfalls the API does not enforce.

---

## Quick start

### Config & DataSource

```go
ds, err := pgxext.NewDataSource(ctx,
    pgxext.NewConfig().
        WithHost("localhost").
        WithPort(5432).
        WithDatabase("mydb").
        WithUser("alice").
        WithPassword("secret").
        WithMaxConns(10),
)
```

Or from a URL:

```go
cfg, err := pgxext.NewConfig().WithURL("postgres://alice:secret@localhost/mydb?pool_max_conns=10")
ds, err := pgxext.NewDataSource(ctx, cfg)
```

`ds.Probe(ctx)` checks that the database answers (a ping bounded by `ctx`), for
health endpoints; `ds.Close()` closes the pool.

### Migrations

The migrator synchronizes tables with entities (see `repository.IEntity`
below). The `db` tag names a column; the optional `migrate` tag adds its
properties and constraints, otherwise the SQL type is inferred from the Go
type and only pointers, slices, maps and `pgtype` values are nullable. An
entity without columns creates an empty table.

```go
type Account struct {
    repository.NoIndexes
    ID        int64     `db:"id"         migrate:"identity;pk"`
    Login     string    `db:"login"      migrate:"unique;was:email"`
    Status    string    `db:"status"     migrate:"type:status[ACTIVE,INACTIVE,BLOCKED];default:'ACTIVE'"`
    Balance   string    `db:"balance"    migrate:"type:numeric(20,2);default:0;check:balance >= 0"`
    Nickname  *string   `db:"nickname"`
    CreatedAt time.Time `db:"created_at" migrate:"default:now()"`
}

func (Account) Table() string  { return "accounts" }
func (Account) Schema() string { return "billing" }

type Session struct {
    repository.NoIndexes
    ID        string `db:"id"         migrate:"type:uuid;pk;default:gen_random_uuid()"`
    AccountID int64  `db:"account_id" migrate:"references:billing.accounts(id);on_delete:cascade"`
}

func (Session) Table() string  { return "sessions" }
func (Session) Schema() string { return "billing" }

migrator := migration.NewMigrator(ds, migration.WithSQLFile("migration.sql"))
err := migrator.Up(ctx, nil, Session{}, Account{})   // create or alter until the tables match
plan, err := migrator.PlanUp(ctx, nil, Account{})     // the same SQL, rolled back: plan.WriteFile(path)
err = migrator.Down(ctx, nil, Session{}, Account{})   // drop the tables and their unused enum types
```

`migrate` options are separated by `;`: `type:<sql type>`,
`type:<name>[A,B,…]` (an enum type in the entity's schema), `pk`, `null`,
`notnull`, `unique`, `default:<sql>`, `check:<sql>`,
`references:<table>(<column>)` with `on_delete:` / `on_update:`, `identity`,
`was:<old column>`, and `soft` (the default) or `force` for type changes.

**Table constraints.** Tag options declare constraints over one column. An
entity declares a UNIQUE or FOREIGN KEY over several columns, or a CHECK over
several columns, by implementing `migration.IEntityConstraints` on its value
receiver:

```go
func (TaskJob) Constraints() []migration.Constraint {
    return []migration.Constraint{
        migration.Unique("tenant", "job_id"),
        migration.ForeignKey([]string{"tenant", "task_id"}, "tasks", []string{"tenant", "id"}).OnDelete("CASCADE"),
        migration.Check("(started_at IS NULL) = (worker IS NULL)"),
    }
}
```

They are named as PostgreSQL names unnamed table constraints
(`task_jobs_tenant_job_id_key`, `task_jobs_tenant_task_id_fkey`,
`task_jobs_check`, then `task_jobs_check1`, …), so tables created by plain SQL
with unnamed constraints synchronize without changes. Like column constraints,
`Up` adds them, replaces them when they change and drops them when the entity
no longer declares them. An unqualified foreign key table is in the entity's
schema.

**Type changes.** A change of type, length or precision is detected from the
normalized type (`varchar(10)` to `varchar(20)`, `numeric(20,4)` to
`numeric(20,2)`). With `soft`, a lossy change fails with `ErrLossyChange`
before anything runs: a shorter `varchar`/`char`/`bit`, a smaller `numeric`
scale or fewer integer digits, a narrower integer, floating point to an exact
type or to `real`, fewer fractional seconds, a timestamp to a date or time, an
interval to a time or to fewer fields, a time or timestamp without its zone,
`inet` to `cidr`, `json` to `jsonb`, `character(n)` to another string type, or
a string parsed into a type with a length, precision or interval fields
(text `'1.239'` would become `numeric(5,2)` `1.24`). Other changes run without `USING`, so PostgreSQL's assignment cast
rejects a value that does not fit. Without an assignment cast, a string column
(text to integer) falls back to an explicit cast, whose input rejects values it
cannot parse; any other source (integer to boolean) needs `force`, because its
explicit cast can alter values. With `force`, the change converts with an
explicit cast, truncating strings and rounding numbers instead of failing (a
numeric overflow still fails). A type
change rewrites the table under an `ACCESS EXCLUSIVE` lock, and connections
that prepared statements on the table must reconnect (`cached plan must not
change result type`).

`Up(ctx, types, entities...)` commits additive enum changes first, then
synchronizes entities in a second transaction. Each phase takes the migration
advisory lock (`WithLockKey(key)` changes its key). A failed entity phase keeps
committed type additions. The entity phase creates schemas and tables, renames,
drops, adds and alters columns, and synchronizes constraints and indexes.
PostgreSQL normalizes definitions through temporary probes, so an unchanged
entity plans nothing. `PlanUp` and `PlanDown` roll everything back, including
types; plans list type statements before entity statements. Execute a plan
through the migrator to preserve the commit between phases.

Before any column
changes, `Up` drops the constraints in the way across every table, foreign keys
first: those no longer declared, those whose definition changes, those on a
column whose type changes and the foreign keys that depend on a released key.
Definitions compare under the columns' current names, so a `was:` rename alone
keeps its constraints. It adds the declared ones back afterwards and restores
foreign keys of tables outside the run as they were, following renamed
columns. Adding `identity` to a column with rows moves its sequence past the
stored values. Constraints are
named the way PostgreSQL names them (`accounts_pkey`, `accounts_login_key`,
`accounts_balance_check`, `sessions_account_id_fkey`), and foreign keys are
added once every table exists, so entities can be passed in any order. An
unqualified `references` table is in the entity's schema. Schema and table
names must be lowercase identifiers. Every name a statement writes is quoted
the way the server's `quote_ident` quotes it, so keywords (`order`, `user`)
and mixed-case names read from the catalog are written exactly.

`Up` drops columns and constraints that the entity no longer declares, with
their data; review `PlanUp` before running it against data you keep. A new
`NOT NULL` column (a non-pointer field) needs a `default` when the table has
rows. `Down` drops the foreign keys between its entities first, so they can be
passed in any order; a foreign key from a table outside the run makes it fail.
Triggers, functions and views are application managed through `functional` or
plain SQL. Constraints and indexes added by plain SQL are dropped by the next
`Up` unless the entity declares them.

### Entity indexes

Every entity implements `Indexes() []repository.TableIndex`, usually by embedding
`repository.NoIndexes` when it has none. Index declarations live beside the entity:

```go
func (Account) Indexes() []repository.TableIndex {
    return []repository.TableIndex{
        migration.UniqueIndex("login").Where("status = 'ACTIVE'").Build(),
        migration.Index(migration.Key("created_at").Desc().NullsLast()).
            Include("login").With("fillfactor", "80").Build(),
        migration.Index(migration.Expression("lower(login)")).Named("accounts_login_lower_idx").Build(),
    }
}
```

`Index` and `UniqueIndex` accept column strings, `IndexKey` values and keys made
with `Key` or `Expression`. `Key` supports `Desc`, `NullsFirst`, `NullsLast`,
`Ops(opclass)` and `Collate(name)`. Index builders support `Using(method)`,
`Where`, `Include`, `NullsNotDistinct`, `Named` and `With`; `Build()` produces a
`repository.TableIndex`. This final call keeps fluent method names separate
from descriptor fields such as `Where` and `Include`. Methods are btree (default),
hash, GIN, GiST, BRIN and SPGiST (`migration.BTree`, `Hash`, `GIN`, `GiST`,
`BRIN`, `SPGiST`). Expressions, predicates and storage parameters are trusted SQL.

Names derive as `<table>_<keys>_idx` (`_key` for unique indexes); expression keys
use a stable expression hash. Derived index and constraint names over 63 bytes
receive a stable hash suffix. Explicit index names must fit in 63 bytes.
`Up` manages indexes on the parent of a partitioned table, excludes indexes
owned by primary, unique or exclusion constraints, and drops undeclared indexes.
It records a statement digest in each index comment. Matching digests keep the
index; unmarked indexes with matching PostgreSQL definitions are adopted without
rebuilding. Changed definitions are replaced. Index creation is transactional,
without `CONCURRENTLY`.

### Declared enum types

```go
types := []migration.IType{
    migration.Enum("billing.status", "ACTIVE", "INACTIVE"),
    migration.Enum("billing.status", "BLOCKED"),
}
err := migrator.Up(ctx, types, Account{}, Session{})
plan, err := migrator.PlanUp(ctx, types, Account{}, Session{})
err = migrator.Down(ctx, types, Session{}, Account{})
```

A column's `migrate:"type:billing.status"` refers to that type. Missing names
return `migration.ErrUndeclaredType`; existing PostgreSQL types are accepted.
Inline `type:status[A,B]` remains an implicit declaration in the entity's schema.
Declarations merge labels in first-seen order. Missing labels are placed after
the preceding declared label (a missing first label precedes the first existing
declared label); existing labels keep their relative order. Undeclared labels
remain, since stored rows may use them. The type transaction commits before
columns, defaults and checks use new labels, avoiding SQLSTATE 55P04.

`migration.WithStrictTypes()` restores enum recreation when labels are removed
or reordered, converting columns through text and returning `ErrEnumInUse` when
a table outside the run uses the type. Strict recreation and entities share a
transaction. `Down` drops declared and inline types only after tables are gone
and no column uses them. Schemas remain.

### Partitions and schema placement

```go
func (Event) Partitioning() migration.Partitioning {
    return migration.Partitioning{
        Method: migration.Hash, Keys: []string{"id"}, Partitions: 16,
    }
}

err := migrator.Up(ctx, nil, migration.Place(Event{}, "tenant_a"))
events := repository.NewRepository[Event](ds, repository.WithSchema("tenant_a"))
```

`IEntityPartitioning` is optional. Hash parents receive `<table>_p00`, `_p01`, …;
columns, constraints and indexes synchronize on the parent. Unique and primary
keys must include the partition keys, as PostgreSQL requires. Changing the
method, keys or hash modulus returns `migration.ErrPartitionChange`. Range and
list parents can be declared, with bounds managed by the application.
`Place(entity, schema)` retains the entity's columns, constraints, indexes and
partitioning while overriding its migration schema.

### Repository

A repository works on an entity: a struct with `db` struct tags (pgx
`RowToAddrOfStructByName` convention) that implements `repository.IEntity`,
whose `Schema` and `Table` address its table and `Indexes` declares its secondary
indexes. Implement them on the value
receiver; an empty `Schema` leaves the table unqualified. An entity may also
implement `repository.IEntityHook[T]` to change every statement on its table.

```go
type User struct {
    repository.NoIndexes
    ID    int    `db:"id"`
    Name  string `db:"name"`
    Email string `db:"email"`
}

func (User) Table() string  { return "users" }
func (User) Schema() string { return "" }
```

**Entity hooks and properties**

`OnSelect`, `OnInsert`, `OnUpdate` and `OnDelete`, implemented on the value
receiver, run on a new zero entity each time a statement is built (`Build`,
`Execute` and every other execution method), before anything reaches the
database. They receive a copy of the statement's own `*SelectQuery[T]`,
`*InsertQuery[T]`, `*UpdateQuery[T]` or `*DeleteQuery[T]` and may call any of
its builder methods; the caller's query is never changed. `UpdateQuery.Unset`
removes assignments, for columns a hook manages. Conditions a hook adds with
`Where` are ANDed with all of the caller's; qualify their columns when the
statement has a `Join` or `From`.

`T` is the repository's entity type: a `Repository[*Account]` runs the hooks of
`IEntityHook[*Account]`. A returned error stops the statement. Hooks do not turn an empty statement (an
`Insert` without entities or values, an `Update` without `Set`) into a write.

Entity properties are embeddable columns with fixed update logic. Their
select, insert and delete hooks change nothing:

| Property | Column | Update hook |
| --- | --- | --- |
| `PrimaryKeyUUIDEntityProperty` | `id uuid` PK, `DEFAULT gen_random_uuid()` | drops a `Set` of `id` |
| `PrimaryKeySequenceEntityProperty` | `id bigint` PK, `GENERATED BY DEFAULT AS IDENTITY` | drops a `Set` of `id` |
| `CreatedAtEntityProperty` | `created_at timestamptz NOT NULL DEFAULT now()` | drops a `Set` of `created_at` |
| `UpdatedAtEntityProperty` | `updated_at timestamptz NOT NULL DEFAULT now()` | sets `updated_at = now()`, replacing a `Set` |

An insert writes the columns it is given: `Omit` them to let the column
defaults fill them.

The repository does not inspect how an entity gets its hooks, so follow these
rules:

- implement the hooks on the value receiver; hooks on the pointer receiver of
  an entity type used by value never run;
- embed properties by value, instantiated with the entity type
  (`CreatedAtEntityProperty[Account]`); one embedded by pointer is nil in the
  zero entity, so its hooks panic, and its columns are not mapped;
- an entity that embeds one property inherits its hooks; Go promotes none of
  the hooks of an entity that embeds several, so it implements the hooks
  itself, or none run, and calls them in a row with `repository.OnSelect`,
  `OnInsert`, `OnUpdate` and `OnDelete`.

```go
type Account struct {
    repository.NoIndexes
    repository.PrimaryKeyUUIDEntityProperty[Account]
    repository.CreatedAtEntityProperty[Account]
    repository.UpdatedAtEntityProperty[Account]
    Email string `db:"email"`
}

func (Account) Table() string  { return "accounts" }
func (Account) Schema() string { return "" }

func (account Account) OnSelect(*repository.SelectQuery[Account]) error { return nil }
func (account Account) OnInsert(*repository.InsertQuery[Account]) error { return nil }
func (account Account) OnDelete(*repository.DeleteQuery[Account]) error { return nil }

func (account Account) OnUpdate(query *repository.UpdateQuery[Account]) error {
    return repository.OnUpdate(query, account.PrimaryKeyUUIDEntityProperty,
        account.CreatedAtEntityProperty, account.UpdatedAtEntityProperty)
}

created, err := accounts.Insert().Entity(&Account{Email: "a@example.com"}).
    Omit("id", "created_at", "updated_at").One(ctx) // filled by the column defaults
_, err = accounts.Update().Set("email", "b@example.com").
    Where("id", repository.Equals, created.ID).Execute(ctx) // SET email = $1, updated_at = now()
```

Hooks see the statement, not the entity values it writes, and the update of an
upsert (`OnConflict`, `UpdateOnConflict`) is not an `UpdateQuery`: assign
`updated_at` there yourself. Listing `id` or `created_at` among the upsert's
updated columns overwrites them from `EXCLUDED`.

Create a repository once and reuse it. `WithSchema` overrides the entity's
schema for a table that each deployment places in its own schema:

```go
repo := repository.NewRepository[User](ds)
tenant := repository.NewRepository[User](ds, repository.WithSchema("tenant_a"))
```

**Select**

```go
users, err := repo.Select().
    Where("name", repository.Like, "%alice%").
    OrderBy("name", repository.ASC).
    Limit(20).
    Execute(ctx)
```

**Count**

```go
n, err := repo.Select().
    Where("email", repository.Like, "%@example.com").
    Count(ctx)
```

**Insert**

```go
n, err := repo.Insert().
    Set("name", "Alice").
    Set("email", "alice@example.com").
    Execute(ctx)
```

**Update**

```go
n, err := repo.Update().
    Set("email", "new@example.com").
    Where("id", repository.Equals, 42).
    Execute(ctx)
```

**Delete**

```go
n, err := repo.Delete().
    Where("id", repository.Equals, 42).
    Execute(ctx)
```

**Join**

```go
type UserOrder struct {
    repository.NoIndexes
    UserID  int    `db:"id"`
    Name    string `db:"name"`
    OrderID int    `db:"order_id"`
}

// UserOrder implements IEntity with Table() "users".
repo := repository.NewRepository[UserOrder](ds)
rows, err := repo.Select().
    Join("orders", "users.id", repository.Equals, "orders.user_id").
    Where("orders.status", repository.Equals, "paid").
    Execute(ctx)
```

**Transactions**

A repository is bound to its `DataSource`; a transaction is chosen only when a
statement runs. Every execution method (`Execute`, `First`, `One`, `Exists`,
`Count`, `Collect`, `CollectOne`) takes an optional `pgx.Tx`:

```go
tx, err := ds.NewTransaction(ctx)
// …
_, err = repo.Insert().Set("name", "Alice").Execute(ctx, tx) // runs on tx
n, err := repo.Select().Count(ctx)                           // runs on ds
```

A `nil` transaction (`ErrNilTransaction`) or more than one
(`ErrMultipleTransactions`) is an error, so a statement never silently runs
outside the transaction the caller meant.

**Expressions**

`Raw`, `Cast`, `Any` and `Excluded` build SQL fragments with their own
arguments. `Cast` and `Any` accept only a type name (`uuid`, `text[]`,
`numeric(78, 0)`, `timestamp(3) with time zone`); `Raw` SQL is trusted. They are accepted wherever a value is (`Where`, `Set`) and their
`?` placeholders are renumbered to `$n` when the statement is built (`??`
writes a literal `?`). CTEs bind arguments the same way.

```go
repo.Update().
    Set("updated_at", repository.Raw("NOW()")).
    Set("score", repository.Raw("COALESCE(score, 0) + ?", 1)).
    Where("id", repository.Equals, repository.Any(ids, "int[]")). // id = ANY($n::int[])
    Execute(ctx)
```

**Projection, ordering, paging and locks**

```go
wallets, err := repo.Select().
    Omit("private_key").                          // never read the column
    ColumnExpression("label", repository.Raw("upper(label)")).
    WhereGroup(func(group *repository.Conditions) {
        group.Where("state", repository.Equals, "ready").
            OrWhereExpression(repository.Raw("lease_until <= statement_timestamp()"))
    }).
    OrderBy("available_at", repository.ASC).OrderBy("id", repository.ASC).
    Limit(50).Offset(100).
    ForUpdate().SkipLocked().                     // also ForNoKeyUpdate, ForShare, ForKeyShare, Of, NoWait
    Execute(ctx, tx)
```

`Columns`, `Omit` and `ColumnExpression` scan leniently: fields of the entity
that are not selected keep their zero value. A `ColumnExpression` whose alias is
a property replaces that column. `OrderBy` calls accumulate keys.
`Count` and `Exists` ignore the projection, order, paging and lock. Join tables,
aliases and conditions must be identifiers or qualified identifiers.

**Entities, upserts and RETURNING**

```go
created, err := repo.Insert().
    Entities(&alice, &bob).                       // multi-row VALUES from mapped fields
    Omit("id", "created_at").                     // columns the database fills
    Set("updated_at", repository.Raw("NOW()")).   // overrides or adds a column for every row
    OnConflict("email").
    DoUpdate(func(update *repository.ConflictUpdate) {
        update.SetExcluded("name").
            Set("visits", repository.Raw("users.visits + 1")).
            WhereExpression(repository.Raw("users.locked = FALSE"))
    }).
    Returning("id", "email").                     // empty Returning() returns every mapped property
    All(ctx, tx)

_, err = repo.Insert().Set("email", email).OnConflict("email").DoNothing().One(ctx) // ErrNotFound when skipped
```

`OnConstraint(name)` targets a named constraint. `UpdateOnConflict` remains for
the plain `col = EXCLUDED.col` upsert and cannot be combined with `OnConflict`.
`UpdateQuery` and `DeleteQuery` take `Returning` too and run with `All` or
`One`. `UpdateQuery.From(table, alias)` builds `UPDATE … FROM`, qualifying the
returned columns with the table.

**One, Build and Collect**

`One` returns `ErrNotFound` or `ErrMultipleRows` unless exactly one row
matches (`First` still returns `nil, nil` for no rows). `Build` returns a
statement's SQL and arguments without running it, for a `pgx.Batch` or
hand-written SQL. `Collect[R]` and `CollectOne[R]` run a statement into a
type other than the repository's entity.

```go
sql, args, err := repo.Delete().Where("id", repository.Equals, 42).Build()
summaries, err := repository.Collect[UserSummary](ctx, repo.Select().Where("active", repository.Equals, true), tx)
```

### Notifications

Create a trigger that sends JSON payloads on selected row operations:

```go
notificationSQL := notification.NewNotification("users", "user.changed").
    On(notification.Insert, notification.Update, notification.Delete).
    WithPayloadProperties(
        notification.FromState,
        notification.ToState,
        notification.TableName,
        notification.RowID,
        notification.CreatedAt,
    )

err := notificationSQL.Apply(ctx, ds)
```

The generated payload uses these top-level properties:

```json
{
  "fromState": {},
  "toState": {},
  "tableName": "users",
  "rowId": 42,
  "createdAt": "2026-05-25T12:00:00Z"
}
```

Use `EmptyPayload()` or omit `WithPayloadProperties` to emit `{}`.

Consume notifications with a dedicated LISTEN connection:

```go
consumer := notification.NewConsumer(ds, "user.changed")
err := consumer.Listen(ctx, func(ctx context.Context, event notification.Event) error {
    fmt.Println(event.Payload.TableName, event.Payload.RowID)
    return nil
})
```

### Database objects

Build and apply database-level objects directly or embed the generated SQL in migrations:

```go
view := functional.NewView("public.active_users").
    OrReplace().
    As(`SELECT id, email FROM users WHERE active`)

err := view.Apply(ctx, ds)
```

```go
matView := functional.NewMaterializedView("public.user_totals").
    IfNotExists().
    As(`SELECT user_id, count(*) AS total FROM orders GROUP BY user_id`).
    WithNoData()

err := matView.Apply(ctx, ds)
err = matView.Refresh(ctx, ds, true, true)
```

```go
fn := functional.NewFunction("public.normalize_email").
    OrReplace().
    WithArguments("value text").
    Returns("text").
    Language("sql").
    WithVolatility(functional.Immutable).
    Strict().
    Body(`SELECT lower(trim(value))`)

err := fn.Apply(ctx, ds)
```

### TimescaleDB

The additive `timescaledb` package targets TimescaleDB 2.20+ on PostgreSQL
15–17, and TimescaleDB 2.23+ on PostgreSQL 18. It uses pgx/v5, supports
`TIMESTAMPTZ` time dimensions, and takes `*pgxext.DataSource` directly for
runtime operations. Run every package against the PostgreSQL 16/17/18 and
compatible TimescaleDB matrix with `just test-integration` (or the shorter
`just test` alias). Each matrix row writes a package coverage profile under
`.coverage/`.

```go
source := timescaledb.Relation{Schema: "metrics", Name: "observations"}

hypertable := timescaledb.NewHypertable(source, "observed_at").
    ChunkInterval(timescaledb.FixedInterval(24 * time.Hour)).
    IfNotExists()

if err := hypertable.Apply(ctx, ds); err != nil {
    return err
}

frames, err := timescaledb.NewFrameQuery[Frame](source, "observed_at").
    Bucket(timescaledb.FixedInterval(15 * time.Second)).
    Dimension("series_id").
    Measure(timescaledb.Avg("value").As("average")).
    Between(from, to).
    Where(timescaledb.Equal("series_id", seriesID)).
    Execute(ctx, ds)
```

Extension installation is explicit: use `timescaledb.CreateExtensionSQL()` in
an application migration or call `timescaledb.CreateExtension` from an
authorized bootstrap. The package never installs or drops the extension during
initialization.

Continuous aggregates, real-time aggregation, gapfill, retention, and
columnstore depend on the installed Timescale edition and version. See the
[complete package guide](timescaledb/README.md) for compatibility, safe DDL,
gapfill modes, policy planning, manual refresh, lifecycle warnings,
transactions, metadata, integration tests, and non-goals.

### Utilities

```go
// Scan one row into *T (nil on no rows)
user, err := pgxext.CollectOneRow[User](rows)

// Scan all rows into []*T
users, err := pgxext.CollectRows[User](rows)

// Inspect a Postgres error code / constraint
if pgErr, ok := pgxext.IsPostgresError(err); ok {
    fmt.Println(pgErr.Code, pgErr.ConstraintName)
}
```

### Expressions, natural-key writes and batches

```go
// Select only aggregates into a separate result type.
query := users.Select().Expressions().
    ColumnExpression("total", repository.Raw("count(*)"))
result, err := repository.CollectOne[Total](ctx, query)

rows, err := users.Select().
    OrderByExpression(repository.Raw("lower(name)"), repository.ASCNullsLast).
    OrderBy("id", repository.DESCNullsFirst).Execute(ctx)

// Infer a partial unique index; the target predicate is trusted SQL.
insert := users.Insert().Entity(&user).OnConflict("email").
    Where(repository.Raw("active")).DoUpdate(func(update *repository.ConflictUpdate) {
        update.SetExcluded("name")
    }).ReturningExpression("label", repository.Raw("name || ?", "!"))
label, err := repository.CollectOne[Label](ctx, insert)

// Keys returns entities populated with their migrate:pk columns, in input order.
keys, err := users.Insert().Entities(records...).Omit("id").
    UpsertOn("email").Keys(ctx)

batch := &pgx.Batch{}
_, err = repository.Queue(batch, users.Update().Set("name", "Ada").Where("id", repository.Equals, 1))
results, err := ds.SendBatch(ctx, batch)
tag, err := results.Exec() // read each queued statement in order
err = results.Close()
```

`ASCNullsFirst`, `ASCNullsLast`, `DESCNullsFirst`, `DESCNullsLast` work with both
ordering methods. `ReturningExpression` is available on inserts, updates and
deletes; expressions alone return only their aliases, while `Returning(cols...)`
adds ordinary columns. Use `Collect`/`CollectOne` for those projections.

`UpsertOn` updates inserted non-key columns from `EXCLUDED` unless `DoNothing` or
`DoUpdate` overrides its action. `Keys(ctx, tx...)` reads every row back by the
conflict columns in the same transaction, including rows skipped by a
`DoUpdate` guard. It returns primary-key fields without changing input entities.

`Entities(...)` execution automatically chunks inserts over PostgreSQL's 65,535
bind parameter limit. `Execute` sums row counts; `All` and `Collect` concatenate
returning rows. Chunks run in the caller's transaction or one opened and committed
by the builder. A failed chunk rolls back the owned transaction. `Build` still
produces one statement; `Queue` adds one built statement and rejects oversized
statements. Read batch results through pgx's `Exec`, `Query` or `QueryRow`.

### Transactions and isolated test databases

```go
err := ds.Transact(ctx, func(tx pgx.Tx) error {
    if err := pgxext.Lock(ctx, tx, "billing:reconcile"); err != nil {
        return err
    }
    _, err := accounts.Update().Set("balance", 0).Where("id", repository.Equals, id).Execute(ctx, tx)
    return err
}, pgxext.WithTransactionAttempts(5),
    pgxext.WithTransactionOptions(pgx.TxOptions{IsoLevel: pgx.Serializable}))

// In an integration test; an empty URL skips the test.
ds := pgxtest.Database(t, os.Getenv("TEST_DATABASE_URL"))
err := migration.NewMigrator(ds).Up(t.Context(), nil, Account{})
```

`Transact` commits on nil and rolls back on errors or panics. Serialization
failures (40001) and deadlocks (40P01), including commit failures, retry the entire
callback, with three total attempts by default. Defer external side effects
until it succeeds. `Lock` uses `pg_advisory_xact_lock(hashtextextended(key, 0))`.
`pgxtest.Database` needs CREATEDB privileges, connects to a random database and
registers cleanup that closes the pool and drops the database with `FORCE`.

## Package Layout

```text
github.com/0x626f/pgxext
├── functional/
│   ├── functional.function.go  # Function, NewFunction
│   ├── functional.identifier.go  # identifier quoting and SQL fragment validation
│   ├── functional.materialized.view.go  # MaterializedView, NewMaterializedView
│   ├── functional.types.go  # Volatility, CheckOption
│   └── functional.view.go  # View, NewView
├── migration/
│   ├── migration.catalog.go  # catalog reads: columns, constraints, enums
│   ├── migration.constraint.go  # IEntityConstraints, Constraint, Unique, ForeignKey, Check
│   ├── migration.conversion.go  # lossy type change classification
│   ├── migration.enum.go  # IType, Enum, merging and type phases
│   ├── migration.index.go  # index builders, digests and adoption
│   ├── migration.partition.go  # Partitioning, Place, parent and partition creation
│   ├── migration.inference.go  # Go type → SQL type and nullability
│   ├── migration.migrator.go  # Migrator, NewMigrator, WithSQLFile, Up, Down, PlanUp, PlanDown
│   ├── migration.model.go  # entity → table model, constraint naming
│   ├── migration.namer.go  # identifier quoting as the server's quote_ident
│   ├── migration.plan.go  # Plan
│   ├── migration.tag.go  # migrate tag parsing
│   └── migration.types.go  # TagName, errors
├── notification/
│   ├── notification.consumer.go  # Handler, Consumer, NewConsumer
│   ├── notification.identifier.go  # identifier quoting and literals
│   ├── notification.trigger.go  # Notification, NewNotification
│   └── notification.types.go  # Operation, PayloadProperty, Payload, Event
├── pgxtest/
│   └── pgxtest.database.go  # isolated integration databases and cleanup
├── repository/
│   ├── repository.batch.go  # Queue, chunked insert transactions
│   ├── repository.upsert.go  # natural-key upserts and key readback
│   ├── repository.conditions.go  # Conditions, WHERE groups and rendering
│   ├── repository.conflict.go  # ConflictUpdate, ON CONFLICT rendering
│   ├── repository.entity.go  # IEntity, IEntityHook, entity properties, QualifiedName, ValidateAddress, WithSchema
│   ├── repository.execution.go  # Statement, Collect, CollectOne, transaction selection
│   ├── repository.expression.go  # Expression, Raw, Excluded, Cast, Any
│   ├── repository.hook.go  # OnSelect, OnInsert, OnUpdate, OnDelete, hook application on query copies
│   ├── repository.query.go  # SelectQuery, InsertQuery, UpdateQuery, DeleteQuery
│   ├── repository.repository.go  # Property, Repository, NewRepository
│   └── repository.types.go  # operators, sorting, index descriptors, errors, …
├── timescaledb/
│   ├── timescaledb.bucket.go  # time_bucket rendering
│   ├── timescaledb.columnstore.go  # ColumnStoreOrder, ColumnstoreAscending, ColumnstoreDescending, ColumnstoreSettings, …
│   ├── timescaledb.columnstore.policy.go  # ColumnstorePolicy, ColumnstorePolicyMetadata, NewColumnstorePolicy, ColumnstorePoliciesEqual, …
│   ├── timescaledb.continuous.aggregate.go  # ContinuousAggregate, NewContinuousAggregate, SetRealTime
│   ├── timescaledb.extension.go  # Capabilities, CreateExtensionSQL, CreateExtension, ExtensionInstalled, …
│   ├── timescaledb.frame.go  # FrameQuery, NewFrameQuery
│   ├── timescaledb.hypertable.go  # Hypertable, NewHypertable, HypertableTable, NewHypertableTable, …
│   ├── timescaledb.interval.go  # Interval, FixedInterval, CalendarMonths, OpenEndedInterval
│   ├── timescaledb.lifecycle.go  # LifecycleConfig, DiagnosticSeverity, LifecycleDiagnosticCode, LifecycleDiagnostic, …
│   ├── timescaledb.measure.go  # Measure, Count, Sum, Avg, …
│   ├── timescaledb.metadata.go  # HypertableMetadata, DimensionMetadata, ChunkMetadata, ContinuousAggregateMetadata, …
│   ├── timescaledb.predicate.go  # Predicate, Equal, NotEqual, LessThan, …
│   ├── timescaledb.refresh.go  # RefreshPolicy, RefreshPolicyMetadata, PlanRefreshPolicy, RefreshPoliciesEqual, …
│   ├── timescaledb.retention.go  # RetentionPolicy, RetentionPolicyMetadata, NewRetentionPolicy, RetentionPoliciesEqual, …
│   ├── timescaledb.transaction.go  # transaction helper
│   └── timescaledb.types.go  # Relation, Column, Alias, TrustedExpression, …
├── pgxext.config.go  # Config, NewConfig
├── pgxext.datasource.go  # DataSource, NewDataSource
├── pgxext.transaction.go  # Transact, retry options, Lock
├── pgxext.errors.go  # IsPostgresError
└── pgxext.rows.go  # CollectOneRow, CollectRows
```

Tests mirror their production filenames (`<file>_test.go`). Shared fakes live in
`*.fixtures_test.go`; suites that need live infrastructure use `*.integration_test.go`
and skip without their environment variables. Agents follow [AGENTS.md](AGENTS.md).
