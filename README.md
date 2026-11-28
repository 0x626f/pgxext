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
- **Migration** — transactional SQL migration runner backed by a `migrations` table.
- **Repository** — generic, type-safe query builder (SELECT / INSERT / UPDATE / DELETE) with JOIN and COUNT support, SQL expressions and per-call transactions.
- **Notification** — trigger builder and LISTEN consumer for JSON PostgreSQL notifications.
- **Functional** — builders for PostgreSQL views, materialized views, and functions.
- **TimescaleDB** — safe hypertable, frame/gapfill, continuous-aggregate, policy, and metadata primitives.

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

```go
var schema = migration.MigrationSet{
    {
        Name:      "001_create_users",
        UpQuery:   `CREATE TABLE users (id SERIAL PRIMARY KEY, name TEXT NOT NULL)`,
        DownQuery: `DROP TABLE users`,
    },
}

m := migration.NewMigrator(ctx, ds)
m.Up(schema)   // apply
m.Down(schema) // revert
```

### Repository

Define a model with `db` struct tags (pgx `RowToAddrOfStructByName` convention):

```go
type User struct {
    ID    int    `db:"id"`
    Name  string `db:"name"`
    Email string `db:"email"`
}
```

Create a repository once and reuse it:

```go
repo := repository.NewRepository[User](ds, "users")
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
    UserID  int    `db:"id"`
    Name    string `db:"name"`
    OrderID int    `db:"order_id"`
}

repo := repository.NewRepository[UserOrder](ds, "users")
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
arguments. They are accepted wherever a value is (`Where`, `Set`) and their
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
that are not selected keep their zero value. `OrderBy` calls accumulate keys.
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
│   └── migration.migrator.go  # Migration, MigrationSet, Migrator, NewMigrator
├── notification/
│   ├── notification.consumer.go  # Handler, Consumer, NewConsumer
│   ├── notification.identifier.go  # identifier quoting and literals
│   ├── notification.trigger.go  # Notification, NewNotification
│   └── notification.types.go  # Operation, PayloadProperty, Payload, Event
├── repository/
│   ├── repository.conditions.go  # Conditions, WHERE groups and rendering
│   ├── repository.conflict.go  # ConflictUpdate, ON CONFLICT rendering
│   ├── repository.execution.go  # Statement, Collect, CollectOne, transaction selection
│   ├── repository.expression.go  # Expression, Raw, Excluded, Cast, Any
│   ├── repository.query.go  # SelectQuery, InsertQuery, UpdateQuery, DeleteQuery
│   ├── repository.repository.go  # Property, Repository, NewRepository
│   └── repository.types.go  # Operator, JoinType, SortOption, WhereClause, errors, …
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
├── pgxext.errors.go  # IsPostgresError
└── pgxext.rows.go  # CollectOneRow, CollectRows
```

Tests mirror their production filenames (`<file>_test.go`). Shared fakes live in
`*.fixtures_test.go`; suites that need live infrastructure use `*.integration_test.go`
and skip without their environment variables. Agents follow [AGENTS.md](AGENTS.md).
