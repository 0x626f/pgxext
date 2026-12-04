# Changelog

## Unreleased

### Fixed

- `sslmode=verify-ca` verifies the server chain in `tls.Config.VerifyConnection`
  instead of `VerifyPeerCertificate`, so a resumed TLS session cannot skip the
  check.

## v0.7.0 (2026-11-29)

### Added

- Entity secondary indexes with column and expression keys, ordering and null
  placement, opclasses, collations, access methods, partial predicates, INCLUDE,
  NULLS NOT DISTINCT, storage parameters and stable names. The migrator records
  digests, adopts matching handmade indexes without rebuilding, replaces changed
  indexes and removes undeclared indexes. Index builders end in `Build()` to
  produce a `repository.TableIndex` while preserving its named fields.
- `migration.IType` and `Enum` declarations, merged in first-seen order. Additive
  changes commit before entities can use new labels; undeclared labels remain.
  `WithStrictTypes` restores recreation and `ErrEnumInUse` protection.
- Hash-partitioned parents and child creation through `IEntityPartitioning`,
  `ErrPartitionChange`, schema placement with `Place`, and `WithLockKey`.
- Expression ordering, all four explicit null ordering options, expression-only
  select projections, partial ON CONFLICT targets, and returning expressions on
  inserts, updates and deletes.
- Natural-key `UpsertOn(...).Keys(ctx, tx...)`, including key readback for rows
  skipped by update guards. Keys returns entities populated with primary-key
  fields, in input order.
- Atomic automatic insert chunking above PostgreSQL's 65,535 bind limit, summed
  affected counts and collected returning rows. `repository.Queue` builds and
  queues statements for pgx batches.
- `DataSource.Transact` with bounded configurable serialization/deadlock retries,
  transaction options and `pgxext.Lock` for transaction advisory locks.
- `pgxtest.Database` for isolated integration databases and automatic cleanup.

### Breaking

- `repository.IEntity` requires `Indexes() []repository.TableIndex`.
- `Up`, `Down`, `PlanUp` and `PlanDown` require `types []migration.IType` between
  context and entities.
- Migrations manage secondary indexes and drop indexes entities do not declare.
  Default enum synchronization retains undeclared labels instead of recreating
  the type. Additive types and entities commit in separate transactions; type
  additions survive an entity-phase error.
- Derived constraint names exceeding 63 bytes now include a stable hash suffix.

### Migration

- Embed `repository.NoIndexes` in entities without secondary indexes, or implement
  `Indexes()` on the value receiver.
- Pass `nil` or declared types to every `Up`/`Down`/`PlanUp`/`PlanDown` call:
  `migrator.Up(ctx, nil, Entity{})`.
- Move hand-written CREATE INDEX SQL into `Indexes()` before running the new
  migrator. Matching indexes with the declared names are adopted without rebuilds.
  Use `.Named(existingName).Build()` where existing names differ from derived ones.
- Move deployment enum labels into `[]migration.IType` using `migration.Enum` and
  reference them with `migrate:"type:schema.name"`. Inline declarations still work.
  Choose `WithStrictTypes()` when removing/reordering labels is required.
- Review plans for long derived constraint names; the new stable hash naming can
  replace constraints whose old truncated names collide.

## v0.6.1 (2026-11-29)

### Changed

- The entity properties marshal to lower camel JSON: `id`
  (`PrimaryKeyUUIDEntityProperty`, `PrimaryKeySequenceEntityProperty`),
  `createdAt` and `updatedAt`, so an entity that embeds them keeps API-style
  JSON keys. Before, the keys were the Go field names.

## v0.6.0 (2026-11-28)

### Added

- Table constraints: an entity may implement `migration.IEntityConstraints`
  (`Constraints() []migration.Constraint`, on the value receiver) to declare
  constraints the `migrate` tag cannot express: `migration.Unique(columns...)`
  over several columns, `migration.ForeignKey(columns, table, referenced)` with
  `OnDelete` and `OnUpdate` for a composite foreign key, and
  `migration.Check(expression)` for a check over several columns. They take
  PostgreSQL's default names (`<table>_<columns>_key`, `<table>_<columns>_fkey`,
  `<table>_check`, `<table>_check1`, …), so a table created by plain SQL with
  unnamed constraints synchronizes without changes. `Up` adds, replaces and
  drops them like column constraints.

### Migration

- Before v0.6.0 a composite UNIQUE or FOREIGN KEY added by plain SQL was
  dropped by every `Up`. Declare such constraints with `IEntityConstraints`.

## v0.5.0 (2026-11-28)

### Breaking changes and migration

- `repository.Repository[T]`, `SelectQuery[T]`, `InsertQuery[T]`,
  `UpdateQuery[T]` and `DeleteQuery[T]` require `T repository.IEntity`.
  `NewRepository[T](ds, table)` becomes `NewRepository[T](ds, options...)`: the
  table comes from the entity. Migrate by implementing `Table() string` and
  `Schema() string` on the value receiver of each entity and dropping the table
  argument; use `repository.WithSchema(name)` for a schema chosen at runtime.
- `migration.Migration`, `migration.MigrationSet`, `NewMigrator(ctx, ds)` and
  `Migrator.Up`/`Down(MigrationSet)` are removed. The migrator synchronizes
  tables with entities: `NewMigrator(ds, options...)`, `Up(ctx, entities...)`,
  `Down(ctx, entities...)`, `PlanUp` and `PlanDown`. Hand-written SQL that is
  not a table (triggers, functions, views, extra indexes) moves to the
  `functional` package or plain SQL run by the application. The previous
  runner's `migrations` bookkeeping table is no longer used; drop it once no
  older release runs against the database.
- `Up` drops columns and constraints that an entity no longer declares, with
  their data. Review `PlanUp` before the first run against an existing schema.
- `SelectQuery.OrderBy` appends a key instead of replacing the previous one.
- Joins reject tables, aliases and conditions that are not identifiers or
  qualified identifiers.
- A statement on a repository without a `DataSource` returns
  `ErrNilDataSource` instead of panicking.
- `Greeter` and `GreeterOrEqual` are deprecated aliases of `Greater` and
  `GreaterOrEqual`; `go fix` rewrites them.

### Added

- Per-call transactions: every execution method takes an optional `pgx.Tx`.
- `Build`, `Collect`, `CollectOne`, `One`, `ErrNotFound`, `ErrMultipleRows`.
- Expressions: `Raw`, `Cast`, `Any`, `Excluded`; CTE arguments.
- Select: `Columns`, `Omit`, `ColumnExpression`, `Offset`, row locks,
  `WhereExpression`, `WhereGroup` and `Conditions`.
- Insert: `Entity`, `Entities`, `Omit`, `OnConflict`, `OnConstraint`,
  `DoNothing`, `DoUpdate` with `ConflictUpdate`; `Returning`, `All` and `One` on
  insert, update and delete; `UpdateQuery.From`.
- `repository.IEntity`, `WithSchema`, `QualifiedName`, `ValidateAddress`,
  `Repository.Name`.
- Entity hooks: an entity type `T` may implement `IEntityHook[T]` to change a
  copy of each of its statements (`*SelectQuery[T]` … `*DeleteQuery[T]`)
  whenever it is built, including `Build`; the `OnSelect`, `OnInsert`,
  `OnUpdate` and `OnDelete` helpers call several in a row.
  `UpdateQuery.Unset` removes assignments.
- `ai/skills/pgxext/SKILL.md`: a usage guide for AI agents that use the module
  as a dependency, linked from `AGENTS.md` and the README.
- Entity properties, generic over the entity type:
  `PrimaryKeyUUIDEntityProperty[T]`, `PrimaryKeySequenceEntityProperty[T]`,
  `CreatedAtEntityProperty[T]` and `UpdatedAtEntityProperty[T]`.
- `migration.Migrator` with the `migrate` struct tag, enum literal types,
  `soft`/`force` type changes, `ErrLossyChange`, `ErrEnumInUse`, `Plan` and
  `WithSQLFile`.
