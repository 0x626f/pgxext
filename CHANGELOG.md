# Changelog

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
