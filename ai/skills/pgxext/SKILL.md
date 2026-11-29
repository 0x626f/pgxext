---
name: pgxext
description: Use github.com/0x626f/pgxext correctly from another Go project — connecting (Config, DataSource), mapping entities, building queries with repository, entity hooks and properties (id, created_at, updated_at), synchronizing tables with migration, triggers and LISTEN with notification, views and functions with functional, and the timescaledb package. Use whenever code imports github.com/0x626f/pgxext or one of its packages, or when choosing how to persist data in a project that depends on it. It states the rules and pitfalls that the API does not enforce.
---

# Using pgxext

`github.com/0x626f/pgxext` is a PostgreSQL toolkit on top of `pgx/v5`
(`pgxpool`). It requires the Go version in its `go.mod` (1.26). This guide is
for code that **depends on** the module. The README holds the full reference;
`go doc github.com/0x626f/pgxext/<package> <Name>` holds the exact contracts.
Read the doc comment of anything you call that this guide does not cover.

## 1. Pick the package

| Need | Use |
| --- | --- |
| Connection pool, raw SQL, transactions, batches | `pgxext` (`Config`, `DataSource`) |
| CRUD on one table, typed rows | `repository` |
| Create and alter tables from structs | `migration` |
| Triggers that NOTIFY, LISTEN consumers | `notification` |
| Views, materialized views, SQL functions | `functional` |
| Hypertables, time buckets, continuous aggregates, policies | `timescaledb` (see `timescaledb/README.md`) |
| Scan arbitrary `pgx.Rows` into structs | `pgxext.CollectRows`, `pgxext.CollectOneRow` |
| Inspect a PostgreSQL error | `pgxext.IsPostgresError` |

Write plain SQL through `DataSource` only for what no package covers (triggers of your own and one-off reports). Do not wrap the repository in a second query builder.

## 2. Connect once

```go
config, err := pgxext.NewConfig().WithURL(os.Getenv("DATABASE_URL"))
if err != nil {
    return err
}
ds, err := pgxext.NewDataSource(ctx, config.WithApplicationName("billing"))
if err != nil {
    return err
}
defer ds.Close()
```

- Create **one** `DataSource` per process and share it; it is a pool
  (`*pgxpool.Pool` is embedded). Never create one per request.
- Every call that does I/O takes `ctx` first; pass the caller's context.
- `ds.Probe(ctx)` is the health check. `ds.NewTransaction(ctx)` starts a
  transaction; the caller commits or rolls back.
- `ds.Transact(ctx, func(tx pgx.Tx) error { ... }, opts...)` commits on nil,
  rolls back on error/panic and retries serialization failures (40001) and
  deadlocks (40P01). Default: three total attempts; configure with
  `WithTransactionAttempts(n)` and `WithTransactionOptions(pgx.TxOptions{...})`.
  Callbacks may run repeatedly; perform external side effects after success.
- `pgxext.Lock(ctx, tx, key)` takes a transaction advisory lock using
  `hashtextextended(key, 0)`.
- Never log or put in errors the URL, password or a full DSN.

## 3. Entities

An entity is a struct whose `db` tags name the columns, with `Table()` and
`Schema()` and `Indexes()` **on the value receiver**. Embed `NoIndexes` for none:

```go
type Account struct {
    repository.NoIndexes
    ID    int64  `db:"id"    migrate:"identity;pk"`
    Email string `db:"email" migrate:"unique"`
}

func (Account) Table() string  { return "accounts" }
func (Account) Schema() string { return "billing" } // "" uses the search_path
```

- Table, schema and column names are lowercase identifiers. An untagged
  exported field maps to its Go name, `db:"-"` skips a field, and an embedded
  struct (by value) contributes its fields; embedded pointers are not mapped.
- Use the same entity for `repository` and `migration`: the `migrate` tag is
  ignored by the repository.
- `repository.WithSchema("tenant_a")` overrides the schema per repository.

## 4. Repository

```go
accounts := repository.NewRepository[Account](ds) // once, at wiring time

account, err := accounts.Select().Where("email", repository.Equals, email).One(ctx)
switch {
case errors.Is(err, repository.ErrNotFound):
    // no row
case err != nil:
    return err
}

created, err := accounts.Insert().Entity(&Account{Email: email}).Omit("id").One(ctx) // RETURNING every column
affected, err := accounts.Update().Set("email", next).Where("id", repository.Equals, id).Execute(ctx)
_, err = accounts.Delete().Where("id", repository.Equals, id).Execute(ctx, tx)
```

Rules the type system does not enforce:

- **Values are always arguments.** Pass user input only as `Where`/`Set`
  values or `Raw`/`Cast`/`Any` arguments, which bind as `$n`. Never format a
  value into a string.
- **Property names, join tables and aliases are identifiers, not input.** They
  are validated (an unknown property or a non-identifier is an error), but
  never derive them from a request without mapping it through your own
  allow-list (for example a sort field).
- **`Raw(sql, args...)` is trusted SQL.** Its `?` placeholders bind `args`
  (`??` is a literal `?`); only static application code may write the
  fragment. `Cast(value, "uuid")` and `Any(values, "int[]")` take a type name.
- **Execution methods:** `Execute` returns rows (select) or the affected count
  (insert, update, delete). `One` returns `ErrNotFound` or `ErrMultipleRows`;
  `First` returns `nil, nil` when nothing matches. `All`/`One` on insert,
  update and delete use `RETURNING` (every column unless `Returning(cols...)`).
  `Count` and `Exists` ignore projection, order, paging and locks.
- **Transactions:** pass the transaction as the last argument of any execution
  method: `Execute(ctx, tx)`. At most one; a nil transaction is an error, never
  a silent fallback to the pool.
- **Projection** (`Columns`, `Omit`, `ColumnExpression`) leaves unselected
  fields at their zero value. To scan into another type, use
  `repository.Collect[R](ctx, query, tx...)` or `CollectOne[R]`.
- **Conditions:** consecutive `OrWhere` calls group with the preceding
  `Where`: `Where(a).OrWhere(b).Where(c)` is `(a OR b) AND c`. Use
  `WhereGroup(func(group *repository.Conditions) { … })` for explicit
  parentheses. `Where(col, repository.In)` with no values is `FALSE`.
- **Joins** take a qualified column on both sides
  (`Join("orders", "users.id", repository.Equals, "orders.user_id")`); qualify
  properties that exist in both tables.
- **Upserts:** `OnConflict(cols...)` or `OnConstraint(name)`, then
  `DoNothing()` or `DoUpdate(func(update *repository.ConflictUpdate) {
  update.SetExcluded("name") })`. A row skipped by `DoNothing` makes `One`
  return `ErrNotFound`.
- **Expressions:** `OrderByExpression(expr, sort)` and `OrderBy` support
  `ASCNullsFirst`, `ASCNullsLast`, `DESCNullsFirst`, `DESCNullsLast`.
  `Select().Expressions().ColumnExpression("total", Raw("count(*)"))` selects
  expressions alone; read aggregates with `Collect`/`CollectOne`.
- **Conflict predicates:** `OnConflict(cols...).Where(Raw("active"))` infers a
  partial unique index. `ConflictUpdate.Where` instead guards the update action.
- **Returning expressions:** Insert/Update/Delete `.ReturningExpression(alias,
  expr)` returns only expressions unless Returning columns are also listed.
  Read them with Collect/CollectOne.
- **Natural keys:** `Insert().Entities(rows...).Omit("id").UpsertOn(cols...).Keys(ctx,
  tx...)` returns one entity per input, populated with migrate:pk fields, including
  conflict rows skipped by an update guard. It owns a transaction when no tx is
  passed. UpsertOn defaults to updating inserted non-key columns; set an explicit
  DoUpdate to control assignments (especially created_at and updated_at).
- **Large inserts:** Entities execution chunks statements above 65,535 binds,
  atomically in the caller's tx or an owned transaction. Execute sums counts;
  All and Collect concatenate returning rows. Build remains one statement.
- **Batch:** `repository.Queue(batch, statement)` applies hooks and queues one
  statement; read pgx BatchResults in order and close them. Use Execute for
  oversized inserts, since Queue rejects statements above the bind limit.
- **`Build()`** returns the SQL and arguments without running them, for a
  `pgx.Batch`; it applies entity hooks exactly as execution does.
- An `Insert` with no entities and no `Set`, or an `Update` with no `Set`, is
  an error; it never writes.

## 5. Entity hooks and properties

An entity type `T` may implement `repository.IEntityHook[T]`:

```go
OnSelect(query *repository.SelectQuery[T]) error
OnInsert(query *repository.InsertQuery[T]) error
OnUpdate(query *repository.UpdateQuery[T]) error
OnDelete(query *repository.DeleteQuery[T]) error
```

The repository calls them every time it builds a statement (every execution
method and `Build`) with a **copy** of the query, before anything reaches the
database; the caller's query never changes. A hook may call any builder method
of the copy (`Where`, `Set`, `Unset`, …). A returned error stops the
statement. Typical uses: tenant scoping, soft delete filters, immutable
columns.

The four entity properties carry fixed **update** logic; their select, insert
and delete hooks do nothing. Their fields marshal to JSON as `id`, `createdAt`
and `updatedAt`:

| Property | Column | Update hook |
| --- | --- | --- |
| `PrimaryKeyUUIDEntityProperty[T]` | `id uuid` PK, default `gen_random_uuid()` (`pgtype.UUID`) | drops a `Set` of `id` |
| `PrimaryKeySequenceEntityProperty[T]` | `id bigint` identity PK (`int64`) | drops a `Set` of `id` |
| `CreatedAtEntityProperty[T]` | `created_at timestamptz NOT NULL DEFAULT now()` | drops a `Set` of `created_at` |
| `UpdatedAtEntityProperty[T]` | `updated_at timestamptz NOT NULL DEFAULT now()` | sets `updated_at = now()`, replacing a `Set` |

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

func (Account) OnSelect(*repository.SelectQuery[Account]) error { return nil }
func (Account) OnInsert(*repository.InsertQuery[Account]) error { return nil }
func (Account) OnDelete(*repository.DeleteQuery[Account]) error { return nil }

func (account Account) OnUpdate(query *repository.UpdateQuery[Account]) error {
    return repository.OnUpdate(query,
        account.PrimaryKeyUUIDEntityProperty,
        account.CreatedAtEntityProperty,
        account.UpdatedAtEntityProperty,
    )
}

created, err := accounts.Insert().Entity(&Account{Email: email}).
    Omit("id", "created_at", "updated_at"). // let the column defaults fill them
    One(ctx)
```

The repository does **not** check how an entity gets its hooks. Follow these
rules or the hooks silently do not run:

1. Instantiate every property with the entity type itself:
   `CreatedAtEntityProperty[Account]` inside `Account`. `T` is the
   repository's entity type: `Repository[*Account]` runs `IEntityHook[*Account]`.
2. Embed properties **by value**. A property embedded by pointer is nil in the
   zero entity (its hooks panic) and its columns are not mapped.
3. Implement hooks on the **value receiver**. Pointer-receiver hooks on an
   entity used by value never run.
4. An entity embedding **one** property inherits its hooks. An entity
   embedding **several** gets none of them (Go does not promote ambiguous
   methods): it must implement all four hooks and combine the properties with
   `repository.OnSelect`/`OnInsert`/`OnUpdate`/`OnDelete`, which run hooks in
   order and stop at the first error.
5. A hook receives the statement, never the entity values being written, and
   its receiver is shared by every statement: never mutate it.

Pitfalls:

- Inserts write every mapped column. Without `Omit("id", …)` a zero
  `pgtype.UUID` is sent as NULL and violates the primary key; a zero `int64`
  id is inserted as `0`.
- The update of an upsert (`DoUpdate`, `UpdateOnConflict`) is not an
  `UpdateQuery`, so no `OnUpdate` hook runs: assign `updated_at` there
  (`update.Set("updated_at", repository.Raw("now()"))`) and never list `id` or
  `created_at` among its updated columns.
- A hook `Set` adds an assignment; to override the caller's value, call
  `Unset(col)` first.
- Conditions a hook adds are ANDed with everything the caller wrote, but are
  not qualified: qualify columns when the statement may have a `Join` or
  `UPDATE … FROM`.

## 6. Migration

```go
migrator := migration.NewMigrator(ds)
plan, err := migrator.PlanUp(ctx, nil, Account{}, Session{}) // review: plan.String()
err = migrator.Up(ctx, nil, Account{}, Session{}) // types commit before entities; advisory lock per phase
```

- `migrate` tag options, separated by `;`: `type:<sql>`, `type:name[A,B]`
  (enum), `pk`, `null`, `notnull`, `unique`, `default:<sql>`, `check:<sql>`,
  `references:<table>(<col>)` with `on_delete:`/`on_update:`, `identity`,
  `was:<old column>`, `soft` (default) or `force`.
- Nullability follows the Go type: pointers, slices, maps and `pgtype` values
  are nullable; anything else is `NOT NULL`. A new `NOT NULL` column on a table
  with rows needs a `default`.
- **`Up` is destructive.** It drops columns and constraints the entity no
  longer declares, with their data. Run `PlanUp` and review it before running
  `Up` against data you keep; rename with `was:` instead of remove-and-add.
- Lossy type changes fail with `migration.ErrLossyChange` unless the column
  has `force`. Do not add `force` to get past the error without confirming the
  data loss is acceptable.
- Pass every entity of a run together; order does not matter. Pass nil or declared
  `[]migration.IType` before the entities to Up/Down/PlanUp/PlanDown. Types merge
  labels in first-seen order and keep undeclared labels. Additive types commit
  before the entity transaction; a failed entity phase keeps those additions.
  `WithStrictTypes()` restores recreation and `ErrEnumInUse` for outside users.
  Plans roll back all phases; execute them through the migrator to retain the
  commit boundary needed by new enum labels.
- Constraints over several columns (composite UNIQUE, composite FOREIGN KEY,
  a CHECK over several columns) are declared by implementing
  `migration.IEntityConstraints` on the entity's value receiver:
  `Constraints() []migration.Constraint` returning `migration.Unique(cols...)`,
  `migration.ForeignKey(cols, table, referenced).OnDelete(action)` and
  `migration.Check(expression)`. They take PostgreSQL's default names, so
  tables created by plain SQL with unnamed constraints synchronize unchanged.
- **Never add a constraint with plain SQL**: the next `Up` drops every
  constraint the entity does not declare. Declare it on the entity.
- Indexes are managed: implement `Indexes() []repository.TableIndex`. Build
  descriptors with `migration.Index("column").Where("active").Build()` or
  `UniqueIndex`; fluent builders end in `Build()` because descriptor fields share
  their method names. Keys accept strings, `IndexKey` and `Key`/`Expression`.
  Use `Key("created_at").Desc().NullsLast()`, `.Ops("jsonb_path_ops")` for GIN,
  `.Using(migration.GIN)`, `.Include(...)`, `.NullsNotDistinct()`, `.Named(...)`
  and `.With(key, value)`. SQL fragments are trusted static application SQL.
  Up adopts matching unmarked indexes without rebuilding, tracks statement
  digests in comments, replaces changed indexes and drops undeclared ones.
  Move hand-written CREATE INDEX statements into Indexes before upgrading.
- Types: `migration.Enum("schema.name", "A", "B")` implements `IType`. Several
  declarations merge; inline `type:name[A,B]` merges too. Use `type:schema.name`
  on columns. Missing undeclared names fail with `ErrUndeclaredType`. Down drops
  unused declared types after tables. Move deployment enum labels into ITypes.
- Partitioning: optional `IEntityPartitioning.Partitioning() Partitioning`, with
  `Method: migration.Hash`, `Keys: []string{"id"}`, `Partitions: 16`, creates a
  parent and `_p00`… children. Parent indexes propagate. Changing method, keys
  or hash modulus fails with `ErrPartitionChange`. Range/List parents leave
  partition bounds application managed.
- `migration.Place(entity, schema)` matches `repository.WithSchema(schema)` for
  queries. Place preserves indexes, constraints and partitioning.
- `migration.WithLockKey(key)` selects the migration transaction advisory lock.
- Not managed: triggers, functions, views. Use `functional`, `notification` or
  plain SQL after Up.
- `migration.WithSQLFile(path)` writes the SQL of each run to a file.

## 7. Notification, functional, timescaledb

- `notification.NewNotification(table, event).On(notification.Insert,
  notification.Update).WithPayloadProperties(…).Apply(ctx, ds)` installs a
  trigger. `notification.NewConsumer(ds, channel).Listen(ctx, handler)` holds a
  dedicated connection and blocks until `ctx` is canceled or `handler` returns
  an error: run it in a goroutine you own and cancel it on shutdown. Payloads
  are JSON; keep them small (PostgreSQL limits a notification to 8000 bytes).
- `functional.NewView`, `NewMaterializedView`, `NewFunction` build DDL; `As`
  and `Body` take trusted static SQL. `Apply(ctx, ds)` runs it; `BuildSQL()`
  returns it for your own migrations.
- `timescaledb` never installs the extension on its own: call
  `timescaledb.CreateExtension` (or embed `CreateExtensionSQL()`) from an
  authorized bootstrap. `TrustedExpression` is static application SQL only;
  runtime values go through typed predicates (`timescaledb.Equal(col, value)`).
  Read `timescaledb/README.md` before using continuous aggregates, policies or
  columnstore: they depend on the installed edition and version.

## 8. Errors

- Compare with `errors.Is`: `repository.ErrNotFound`, `ErrMultipleRows`,
  `ErrNilDataSource`, `ErrNilTransaction`, `ErrMultipleTransactions`,
  `ErrInvalidExpression`, `ErrInvalidAddress`; `migration.ErrLossyChange`,
  `ErrEnumInUse`, `ErrUndeclaredType`, `ErrPartitionChange`, `ErrInvalidEntity`,
  `ErrInvalidTag`, `ErrUnsupportedType`.
  Never match error text.
- Translate database errors at your repository boundary:
  `if pgErr, ok := pgxext.IsPostgresError(err); ok && pgErr.Code == "23505" { … }`
  (unique violation), using `pgErr.ConstraintName` to tell constraints apart.
- Hook errors are wrapped (`<table> repository: OnUpdate: <err>`) and keep
  `errors.Is`.

## 9. Testing code that uses pgxext

- Unit-test statement construction offline with `Build()`: compare the SQL and
  arguments; no database is needed.
- Test against a real PostgreSQL for behavior (constraints, defaults,
  RETURNING, migrations), gated by an environment variable such as
  `TEST_DATABASE_URL`, skipping when it is unset. Run each test inside a
  transaction you roll back, or in a schema of its own.
- `pgxtest.Database(t, url)` creates a random isolated database, connects and
  registers pool close plus DROP DATABASE WITH (FORCE). Empty URL skips the
  test; the PostgreSQL role needs CREATEDB. Use the existing TEST_DATABASE_URL
  harness, then assert PlanUp is empty after every successful Up.
- Do not mock `DataSource` to assert SQL strings: assert `Build()` instead.

## 10. Checklist before finishing

- [ ] One shared `DataSource`; `ctx` passed through; transaction passed as the
      last argument where the work must be atomic.
- [ ] No request value formatted into SQL, property names or `Raw` fragments.
- [ ] Entities: value receivers, lowercase names, properties embedded by value
      and instantiated with the entity type; several properties → all four
      hooks implemented and combined.
- [ ] Inserts `Omit` columns the database fills; upserts assign `updated_at`.
- [ ] `ErrNotFound` handled where `One` is used; `First`'s `nil, nil` handled.
- [ ] `PlanUp` reviewed before `Up` reaches data you keep; no unexplained
      `force`.
- [ ] Long-running `Consumer.Listen` owned by a goroutine with a cancelable
      context.
