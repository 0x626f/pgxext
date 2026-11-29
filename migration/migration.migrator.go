package migration

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/0x626f/pgxext"
	"github.com/0x626f/pgxext/repository"
	"github.com/jackc/pgx/v5"
)

// lockKey serializes migrators: every run takes this transaction-scoped
// advisory lock first.
const lockKey = "pgxext.migration"

// datatypeMismatch is the SQLSTATE of a column that "cannot be cast
// automatically" to its new type.
const datatypeMismatch = "42804"

// probeTable is the temporary table a run creates to let PostgreSQL normalize
// the desired column types, defaults and constraints for comparison.
const probeTable = "pg_temp.pgxext_probe"

// Migrator synchronizes types and tables with declarations. Additive types
// commit before the entity transaction so defaults can use new labels. Strict
// type recreation and entities share one transaction. Plans always roll back.
type Migrator struct {
	source      *pgxext.DataSource
	strictTypes bool
	lockKey     string
	sqlFile     string
}

// Option configures a Migrator.
type Option func(*Migrator)

// WithSQLFile makes Up and Down write the SQL they applied to path after the
// transaction commits, replacing the file.
func WithSQLFile(path string) Option {
	return func(migrator *Migrator) {
		migrator.sqlFile = path
	}
}

// NewMigrator creates a Migrator that runs on source.
func NewMigrator(source *pgxext.DataSource, options ...Option) *Migrator {
	migrator := &Migrator{source: source, lockKey: lockKey}
	for _, option := range options {
		option(migrator)
	}
	return migrator
}

// Up creates or alters the table of every entity until it matches the
// entity: it creates missing schemas, enum types and tables; adds, renames
// (was), alters and drops columns; and adds, replaces and drops the primary
// key, unique, check and foreign key constraints. Columns and constraints that
// the entity does not declare are dropped, with their data. Foreign keys are
// added after every table exists, so entities may reference each other in any
// order.
func (migrator *Migrator) Up(
	ctx context.Context,
	types []IType,
	entities ...repository.IEntity,
) error {
	_, err := migrator.run(ctx, types, entities, (*synchronizer).up, true, true)
	return err
}

// Down drops the foreign keys between the entities' tables, then the tables
// in reverse order, and then the enum types they declared that no column uses
// any more. Schemas are kept. A foreign key of a table outside the run that
// references one of the tables makes Down fail.
func (migrator *Migrator) Down(
	ctx context.Context,
	types []IType,
	entities ...repository.IEntity,
) error {
	_, err := migrator.run(ctx, types, entities, (*synchronizer).down, true, false)
	return err
}

// PlanUp returns the SQL that Up would run, running it in a transaction that
// is rolled back.
func (migrator *Migrator) PlanUp(
	ctx context.Context,
	types []IType,
	entities ...repository.IEntity,
) (*Plan, error) {
	return migrator.run(ctx, types, entities, (*synchronizer).up, false, true)
}

// PlanDown returns the SQL that Down would run, running it in a transaction
// that is rolled back.
func (migrator *Migrator) PlanDown(
	ctx context.Context,
	types []IType,
	entities ...repository.IEntity,
) (*Plan, error) {
	return migrator.run(ctx, types, entities, (*synchronizer).down, false, false)
}

func (migrator *Migrator) run(
	ctx context.Context,
	types []IType,
	entities []repository.IEntity,
	direction func(*synchronizer, context.Context, []tableModel) error,
	commit bool,
	up bool,
) (*Plan, error) {
	models, err := newTableModels(entities)
	if err != nil {
		return nil, err
	}
	if migrator.source == nil {
		return nil, ErrNilDataSource
	}
	enums, err := mergeTypes(types, models)
	if err != nil {
		return nil, err
	}
	tx, err := migrator.source.NewTransaction(ctx)
	if err != nil {
		return nil, err
	}
	defer func() {
		if tx != nil {
			_ = tx.Rollback(context.WithoutCancel(ctx))
		}
	}()
	start := func() (*synchronizer, error) {
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext($1))`, migrator.lockKey); err != nil {
			return nil, err
		}
		keywords, err := readKeywords(ctx, tx)
		if err != nil {
			return nil, err
		}
		return &synchronizer{tx: tx, plan: &Plan{}, names: namer{keywords: keywords}, replacedTypes: map[string]struct{}{}}, nil
	}
	sync, err := start()
	if err != nil {
		return nil, err
	}
	if up {
		if err := sync.resolveTypes(ctx, models, enums); err != nil {
			return nil, err
		}
		if migrator.strictTypes {
			if err := sync.schemas(ctx, models); err != nil {
				return nil, err
			}
			for _, enum := range enums {
				if enum.schema != "" {
					if err := sync.schemas(ctx, []tableModel{{schema: enum.schema}}); err != nil {
						return nil, err
					}
				}
				if err := sync.enum(ctx, enum, models); err != nil {
					return nil, err
				}
			}
		} else {
			if !commit {
				if _, err := tx.Exec(ctx, "SAVEPOINT pgxext_types"); err != nil {
					return nil, err
				}
			}
			if err := sync.additiveTypes(ctx, enums); err != nil {
				return nil, err
			}
			if commit {
				if err := tx.Commit(ctx); err != nil {
					return nil, err
				}
				plan := sync.plan
				tx, err = migrator.source.NewTransaction(ctx)
				if err != nil {
					return nil, err
				}
				sync, err = start()
				if err != nil {
					return nil, err
				}
				sync.plan = plan
			} else {
				// Replace only enums with newly added labels in the rolled-back
				// planning transaction. This permits defaults to use those labels.
				if _, err := tx.Exec(ctx, "ROLLBACK TO SAVEPOINT pgxext_types"); err != nil {
					return nil, err
				}
				if err := sync.preparePlannedTypes(ctx, enums, models); err != nil {
					return nil, err
				}
			}
		}
		if err := sync.resolveTypes(ctx, models, enums); err != nil {
			return nil, err
		}
	}
	if err := direction(sync, ctx, models); err != nil {
		return nil, err
	}
	if !up {
		if err := sync.dropTypes(ctx, enums); err != nil {
			return nil, err
		}
	}

	if !commit {
		return sync.plan, nil
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	if migrator.sqlFile != "" {
		if err := sync.plan.WriteFile(migrator.sqlFile); err != nil {
			return sync.plan, fmt.Errorf("migration: applied, but writing %s failed: %w", migrator.sqlFile, err)
		}
	}
	return sync.plan, nil
}

// newTableModels maps every entity, rejecting two entities of one table.
func newTableModels(entities []repository.IEntity) ([]tableModel, error) {
	models := make([]tableModel, 0, len(entities))
	for _, entity := range entities {
		model, err := newTableModel(entity)
		if err != nil {
			return nil, err
		}
		if slices.ContainsFunc(models, func(other tableModel) bool { return other.name() == model.name() }) {
			return nil, fmt.Errorf("%w: table %s is mapped by two entities", ErrInvalidEntity, model.name())
		}

		models = append(models, model)
	}
	return models, nil
}

// synchronizer runs one migration in tx, recording every changing statement.
type synchronizer struct {
	tx    pgx.Tx
	plan  *Plan
	names namer
	// replaced are the renamed enum types to drop once their columns moved
	// to the recreated type, as statements write them.
	replaced []string
	// replacedTypes are the renamed enum types as format_type renders them,
	// so that their columns convert to the new type through text.
	replacedTypes map[string]struct{}
	// restore are foreign keys of tables outside the run that were dropped
	// with a constraint or column they depend on; they are added back once
	// the columns changed.
	restore []restoredKey
}

// restoredKey is a foreign key of a table outside the run to add back, with
// the renames of the referenced table's columns.
type restoredKey struct {
	constraint liveConstraint
	renames    map[string]string
}

// apply records and runs a changing statement.
func (sync *synchronizer) apply(ctx context.Context, statement string) error {
	sync.plan.add(statement)
	if _, err := sync.tx.Exec(ctx, statement); err != nil {
		return fmt.Errorf("migration: %s: %w", statement, err)
	}
	return nil
}

func (sync *synchronizer) up(ctx context.Context, models []tableModel) error {
	if err := sync.schemas(ctx, models); err != nil {
		return err
	}
	if err := sync.release(ctx, models); err != nil {
		return err
	}
	for _, model := range models {
		if err := sync.table(ctx, model); err != nil {
			return err
		}
	}
	if err := sync.constraints(ctx, models); err != nil {
		return err
	}
	for _, key := range sync.restore {
		definition := sync.renameReferences(key.constraint, key.renames)
		statement := "ALTER TABLE " + key.constraint.table + " ADD CONSTRAINT " + sync.names.quote(key.constraint.name) + " " + definition
		if err := sync.apply(ctx, statement); err != nil {
			return err
		}
	}
	for _, name := range sync.replaced {
		if err := sync.apply(ctx, "DROP TYPE "+name); err != nil {
			return err
		}
	}
	return nil
}

// renameReferences rewrites the referenced columns of a foreign key
// definition that the run renamed.
func (sync *synchronizer) renameReferences(constraint liveConstraint, renames map[string]string) string {
	renamed := false
	columns := make([]string, len(constraint.referenced))
	for index, column := range constraint.referenced {
		columns[index] = column
		if name, ok := renames[column]; ok {
			columns[index], renamed = name, true
		}
	}
	if !renamed {
		return constraint.definition
	}
	marker := "REFERENCES " + constraint.target + "("
	head, rest, ok := strings.Cut(constraint.definition, marker)
	if !ok {
		return constraint.definition
	}
	_, tail, ok := strings.Cut(rest, ")")
	if !ok {
		return constraint.definition
	}
	return head + marker + sync.names.list(columns) + ")" + tail
}

// down drops the foreign keys between the entities' tables, so the tables
// can be dropped in any order, then the tables in reverse order and the enum
// types no column uses any more.
func (sync *synchronizer) down(ctx context.Context, models []tableModel) error {
	existing := map[string]struct{}{}
	var present []tableModel
	for _, model := range models {
		name, exists, err := relationName(ctx, sync.tx, model.sqlName(sync.names))
		if err != nil {
			return err
		}
		if exists {
			existing[name] = struct{}{}
			present = append(present, model)
		}
	}
	for _, model := range present {
		live, err := readConstraints(ctx, sync.tx, model.sqlName(sync.names))
		if err != nil {
			return err
		}
		for _, constraint := range live {
			_, managed := existing[constraint.target]
			if constraint.kind == "f" && constraint.target != constraint.table && managed {
				if err := sync.apply(ctx, "ALTER TABLE "+constraint.table+" DROP CONSTRAINT "+sync.names.quote(constraint.name)); err != nil {
					return err
				}
			}
		}
	}
	for _, model := range slices.Backward(present) {
		if err := sync.apply(ctx, "DROP TABLE "+model.sqlName(sync.names)); err != nil {
			return err
		}
	}

	return nil
}

// schemas creates the schemas of the tables that do not exist yet.
func (sync *synchronizer) schemas(ctx context.Context, models []tableModel) error {
	seen := map[string]struct{}{}
	for _, model := range models {
		if _, done := seen[model.schema]; model.schema == "" || done {
			continue
		}
		seen[model.schema] = struct{}{}
		exists, err := schemaExists(ctx, sync.tx, model.schema)
		if err != nil {
			return err
		}
		if !exists {
			if err := sync.apply(ctx, "CREATE SCHEMA "+sync.names.quote(model.schema)); err != nil {
				return err
			}
		}
	}
	return nil
}

func (sync *synchronizer) enum(ctx context.Context, enum enumModel, models []tableModel) error {
	name := enum.sqlName(sync.names)
	labels, exists, err := readEnum(ctx, sync.tx, name)
	if err != nil {
		return err
	}
	if !exists {
		return sync.apply(ctx, "CREATE TYPE "+name+" AS ENUM ("+enum.labelsSQL()+")")
	}
	if slices.Equal(labels, enum.labels) {
		return nil
	}
	appended := len(labels) < len(enum.labels) && slices.Equal(labels, enum.labels[:len(labels)])
	if appended {
		used, err := sync.labelsUsed(ctx, enum, models, enum.labels[len(labels):])
		if err != nil {
			return err
		}
		if !used {
			for _, label := range enum.labels[len(labels):] {
				if err := sync.apply(ctx, "ALTER TYPE "+name+" ADD VALUE "+quoteLiteral(label)); err != nil {
					return err
				}
			}
			return nil
		}
	}
	if err := sync.requireManagedUsers(ctx, name, models); err != nil {
		return err
	}
	replaced := enum.name + "_replaced"
	replaced = derivedName(replaced)
	if err := sync.apply(ctx, "ALTER TYPE "+name+" RENAME TO "+sync.names.quote(replaced)); err != nil {
		return err
	}
	replacedName := sync.names.qualified(enum.schema, replaced)
	rendered, _, err := renderType(ctx, sync.tx, replacedName)
	if err != nil {
		return err
	}
	sync.replaced = append(sync.replaced, replacedName)
	sync.replacedTypes[rendered] = struct{}{}
	return sync.apply(ctx, "CREATE TYPE "+name+" AS ENUM ("+enum.labelsSQL()+")")
}

// labelsUsed reports whether the run uses one of the labels that ALTER TYPE
// … ADD VALUE would add: a label added in a transaction cannot be used in it
// (SQLSTATE 55P04). A default or check writing the label, or an existing
// column converted to the type from another type, uses it.
func (sync *synchronizer) labelsUsed(ctx context.Context, enum enumModel, models []tableModel, added []string) (bool, error) {
	for _, label := range added {
		literal := quoteLiteral(label)
		for _, model := range models {
			for _, column := range model.columns {
				if strings.Contains(column.defaultSQL, literal) || strings.Contains(column.check, literal) {
					return true, nil
				}
			}
		}
	}
	rendered, _, err := renderType(ctx, sync.tx, enum.sqlName(sync.names))
	if err != nil {
		return false, err
	}
	for _, model := range models {
		exists, err := tableExists(ctx, sync.tx, model.sqlName(sync.names))
		if err != nil || !exists {
			if err != nil {
				return false, err
			}
			continue
		}
		columns, err := readColumns(ctx, sync.tx, model.sqlName(sync.names))
		if err != nil {
			return false, err
		}
		for _, column := range model.columns {
			if (column.enum == nil || column.enum.qualifiedName() != enum.qualifiedName()) && strings.TrimSuffix(column.sqlType, "[]") != enum.qualifiedName() {
				continue
			}
			index := slices.IndexFunc(columns, func(live liveColumn) bool {
				return live.name == column.name || column.was != "" && live.name == column.was
			})
			if index >= 0 && columns[index].sqlType != rendered {
				return true, nil
			}
		}
	}
	return false, nil
}

// requireManagedUsers fails with ErrEnumInUse when a relation outside the run
// has a column of the enum type: recreating the type would leave it on the
// old type, which the run drops.
func (sync *synchronizer) requireManagedUsers(ctx context.Context, name string, models []tableModel) error {
	managed := map[string]struct{}{}
	for _, model := range models {
		rendered, exists, err := relationName(ctx, sync.tx, model.sqlName(sync.names))
		if err != nil {
			return err
		}
		if exists {
			managed[rendered] = struct{}{}
		}
	}
	users, err := readTypeUsers(ctx, sync.tx, name)
	if err != nil {
		return err
	}
	var outside []string
	for _, user := range users {
		if _, ok := managed[user.table]; !ok {
			outside = append(outside, user.table+"."+user.column)
		}
	}
	if len(outside) > 0 {
		return fmt.Errorf("%w: recreating %s needs %s converted; pass their entities to the run or convert them first",
			ErrEnumInUse, name, strings.Join(outside, ", "))
	}
	return nil
}

// release drops, before any column changes, the constraints that would stand
// in the way: those the entities no longer declare, those whose definition
// changes, those that cover or reference a column whose type changes, and the
// foreign keys that depend on a released primary key or unique constraint.
// Definitions compare under the columns' current names, so a rename alone
// keeps its constraints. Foreign keys go first, across every table. The
// constraints phase adds the declared constraints back; foreign keys of
// tables outside the run are restored as they were.
func (sync *synchronizer) release(ctx context.Context, models []tableModel) error {
	type table struct {
		name        string
		changed     map[string]struct{}
		renames     map[string]string
		live        []liveConstraint
		referencing []liveConstraint
	}
	var tables []table
	managed := map[string]struct{}{}
	released := map[int64]struct{}{}
	seen := map[string]struct{}{}
	var drops []liveConstraint
	drop := func(constraint liveConstraint) bool {
		key := constraint.table + "\x00" + constraint.name
		if _, done := seen[key]; done {
			return false
		}
		seen[key] = struct{}{}
		drops = append(drops, constraint)
		if constraint.kind == "p" || constraint.kind == "u" {
			released[constraint.index] = struct{}{}
		}
		return true
	}
	touches := func(columns []string, changed map[string]struct{}) bool {
		return slices.ContainsFunc(columns, func(column string) bool {
			_, ok := changed[column]
			return ok
		})
	}

	for _, model := range models {
		name, exists, err := relationName(ctx, sync.tx, model.sqlName(sync.names))
		if err != nil {
			return err
		}
		if !exists {
			continue
		}
		managed[name] = struct{}{}
		indexes, err := sync.releasedIndexes(ctx, model)
		if err != nil {
			return err
		}
		for _, index := range indexes {
			released[index] = struct{}{}
		}
		columns, err := readColumns(ctx, sync.tx, model.sqlName(sync.names))
		if err != nil {
			return err
		}
		current, renames := model.currentView(columns)
		changed, err := sync.changedColumns(ctx, model, current, columns)
		if err != nil {
			return err
		}
		desired := model.constraints(sync.names)
		viewed := current.constraints(sync.names)
		for index := range desired {
			desired[index].definition, desired[index].columns = viewed[index].definition, viewed[index].columns
		}
		normalized, err := sync.normalizeConstraints(ctx, current, desired, false)
		if err != nil {
			return err
		}
		live, err := readConstraints(ctx, sync.tx, model.sqlName(sync.names))
		if err != nil {
			return err
		}
		for _, constraint := range live {
			declared := slices.ContainsFunc(desired, func(wanted constraintModel) bool { return wanted.name == constraint.name })
			retyped := touches(constraint.columns, changed) || constraint.target == name && touches(constraint.referenced, changed)
			if !declared || normalized[constraint.name] != constraint.definition || retyped {
				drop(constraint)
			}
		}
		referencing, err := readReferencingKeys(ctx, sync.tx, model.sqlName(sync.names))
		if err != nil {
			return err
		}
		tables = append(tables, table{name: name, changed: changed, renames: renames, live: live, referencing: referencing})
	}
	for _, item := range tables {
		for _, constraint := range item.live {
			if _, depends := released[constraint.index]; constraint.kind == "f" && depends {
				drop(constraint)
			}
		}
		for _, constraint := range item.referencing {
			_, depends := released[constraint.index]
			if !depends && !touches(constraint.referenced, item.changed) {
				continue
			}
			if _, inRun := managed[constraint.table]; drop(constraint) && !inRun {
				sync.restore = append(sync.restore, restoredKey{constraint: constraint, renames: item.renames})
			}
		}
	}

	slices.SortStableFunc(drops, func(left, right liveConstraint) int {
		return boolOrder(left.kind != "f", right.kind != "f")
	})
	for _, constraint := range drops {
		if err := sync.apply(ctx, "ALTER TABLE "+constraint.table+" DROP CONSTRAINT "+sync.names.quote(constraint.name)); err != nil {
			return err
		}
	}
	return nil
}

// currentView returns the model with every column the run renames under its
// current name, and the renames from current to declared names.
func (model tableModel) currentView(live []liveColumn) (tableModel, map[string]string) {
	exists := func(name string) bool {
		return slices.ContainsFunc(live, func(column liveColumn) bool { return column.name == name })
	}
	view := model
	view.columns = slices.Clone(model.columns)
	renames := map[string]string{}
	current := map[string]string{}
	for index, column := range view.columns {
		if column.was != "" && !exists(column.name) && exists(column.was) {
			renames[column.was] = column.name
			current[column.name] = column.was
			view.columns[index].name = column.was
		}
	}
	view.declared = slices.Clone(model.declared)
	for index, constraint := range view.declared {
		columns := slices.Clone(constraint.columns)
		for position, name := range columns {
			if previous, renamed := current[name]; renamed {
				columns[position] = previous
			}
		}
		view.declared[index].columns = columns
	}
	return view, renames
}

// changedColumns returns the current names of the existing table's columns
// whose type the entity changes. current is the model under current names.
func (sync *synchronizer) changedColumns(ctx context.Context, model, current tableModel, columns []liveColumn) (map[string]struct{}, error) {
	probed, err := sync.probeColumns(ctx, model)
	if err != nil {
		return nil, err
	}
	changed := map[string]struct{}{}
	for index, column := range current.columns {
		live := slices.IndexFunc(columns, func(existing liveColumn) bool { return existing.name == column.name })
		if live >= 0 && columns[live].sqlType != probed[model.columns[index].name].sqlType {
			changed[column.name] = struct{}{}
		}
	}
	return changed, nil
}

// table creates a missing table with its columns and non-foreign-key
// constraints, or synchronizes the columns of an existing one.
func (sync *synchronizer) table(ctx context.Context, model tableModel) error {
	exists, err := tableExists(ctx, sync.tx, model.sqlName(sync.names))
	if err != nil {
		return err
	}
	if exists {
		if err := sync.checkPartitioning(ctx, model); err != nil {
			return err
		}
		if err := sync.columns(ctx, model); err != nil {
			return err
		}
		return sync.partitions(ctx, model)
	}
	var parts []string
	for _, column := range model.columns {
		parts = append(parts, column.definition(sync.names))
	}
	for _, constraint := range model.constraints(sync.names) {
		if constraint.kind != "f" {
			parts = append(parts, "CONSTRAINT "+sync.names.quote(constraint.name)+" "+constraint.definition)
		}
	}
	if err := sync.apply(ctx, "CREATE TABLE "+model.sqlName(sync.names)+" ("+strings.Join(parts, ", ")+")"+model.partitionSQL(sync.names)); err != nil {
		return err
	}
	return sync.partitions(ctx, model)
}

// columns renames, drops, adds and alters the columns of an existing table.
func (sync *synchronizer) columns(ctx context.Context, model tableModel) error {
	table := model.sqlName(sync.names)
	columns, err := readColumns(ctx, sync.tx, table)
	if err != nil {
		return err
	}
	live := map[string]liveColumn{}
	for _, column := range columns {
		live[column.name] = column
	}
	probed, err := sync.probeColumns(ctx, model)
	if err != nil {
		return err
	}
	alter := "ALTER TABLE " + table

	for _, column := range model.columns {
		_, current := live[column.name]
		previous, renamed := live[column.was]
		if column.was == "" || current || !renamed {
			continue
		}
		if err := sync.apply(ctx, alter+" RENAME COLUMN "+sync.names.quote(column.was)+" TO "+sync.names.quote(column.name)); err != nil {
			return err
		}
		previous.name = column.name
		live[column.name] = previous
		delete(live, column.was)
	}
	for _, column := range columns {
		_, kept := live[column.name]
		declared := slices.ContainsFunc(model.columns, func(wanted columnModel) bool { return wanted.name == column.name })
		if kept && !declared {
			if err := sync.apply(ctx, alter+" DROP COLUMN "+sync.names.quote(column.name)); err != nil {
				return err
			}
		}
	}
	for _, column := range model.columns {
		current, ok := live[column.name]
		if !ok {
			if err := sync.apply(ctx, alter+" ADD COLUMN "+column.definition(sync.names)); err != nil {
				return err
			}
			continue
		}
		if err := sync.alterColumn(ctx, model, column, current, probed[column.name]); err != nil {
			return err
		}
	}
	return nil
}

// alterColumn changes current into wanted, the column as the probe normalized
// it: the type first, then identity is dropped, the default and nullability
// change, and identity is added last, once the column has no default and is
// NOT NULL as identity requires, with its sequence past the stored values.
func (sync *synchronizer) alterColumn(ctx context.Context, model tableModel, column columnModel, current, wanted liveColumn) error {
	table := model.sqlName(sync.names)
	alter := "ALTER TABLE " + table + " ALTER COLUMN " + sync.names.quote(column.name)
	if current.sqlType != wanted.sqlType {
		_, replacedEnum := sync.replacedTypes[parseTypeName(current.sqlType).base]
		if reason, lossy := lossyConversion(current.sqlType, wanted.sqlType); lossy && !column.force && !replacedEnum {
			return fmt.Errorf(`%w: %s.%s from %s to %s: %s; set migrate:"force" to apply it`,
				ErrLossyChange, model.name(), column.name, current.sqlType, wanted.sqlType, reason)
		}
		if current.defaultSQL != "" {
			if err := sync.apply(ctx, alter+" DROP DEFAULT"); err != nil {
				return err
			}
			current.defaultSQL = ""
		}
		if err := sync.alterType(ctx, model, column, current.sqlType, wanted.sqlType); err != nil {
			return err
		}
	}
	if current.identity && !wanted.identity {
		if err := sync.apply(ctx, alter+" DROP IDENTITY"); err != nil {
			return err
		}
	}
	if current.defaultSQL != wanted.defaultSQL {
		statement := alter + " DROP DEFAULT"
		if wanted.defaultSQL != "" {
			statement = alter + " SET DEFAULT " + column.defaultSQL
		}
		if err := sync.apply(ctx, statement); err != nil {
			return err
		}
	}
	if current.notNull != wanted.notNull {
		statement := alter + " DROP NOT NULL"
		if wanted.notNull {
			statement = alter + " SET NOT NULL"
		}
		if err := sync.apply(ctx, statement); err != nil {
			return err
		}
	}
	if wanted.identity && !current.identity {
		if err := sync.apply(ctx, alter+" ADD GENERATED BY DEFAULT AS IDENTITY"); err != nil {
			return err
		}
		quoted := sync.names.quote(column.name)
		advance := "SELECT setval(pg_get_serial_sequence(" + quoteLiteral(table) + ", " + quoteLiteral(column.name) + "), max(" + quoted + ")) FROM " + table + " HAVING max(" + quoted + ") IS NOT NULL"
		if err := sync.apply(ctx, advance); err != nil {
			return err
		}
	}
	return nil
}

// alterType changes the column's type from one type to another, both as
// format_type renders them. A forced change converts with an explicit cast,
// which truncates and rounds. Otherwise the change relies on PostgreSQL's
// assignment cast, which rejects values that do not fit. Types without an
// assignment cast fall back to an explicit cast only from a string type,
// whose input functions reject values they cannot parse; other explicit casts
// can alter values (integer to boolean, inet to cidr), so they need force.
// Enum targets and columns of a recreated enum convert through text, whose
// input rejects unknown labels.
func (sync *synchronizer) alterType(ctx context.Context, model tableModel, column columnModel, from, to string) error {
	quoted := sync.names.quote(column.name)
	alter := "ALTER TABLE " + model.sqlName(sync.names) + " ALTER COLUMN " + quoted + " TYPE " + column.typeSQL(sync.names)
	source := parseTypeName(from)
	_, replacedEnum := sync.replacedTypes[source.base]
	explicit := alter + " USING " + quoted + "::" + column.typeSQL(sync.names)
	if column.enum != nil || replacedEnum {
		through := "::text"
		if source.dimensions > 0 {
			through = "::text[]"
		}
		explicit = alter + " USING " + quoted + through + "::" + column.typeSQL(sync.names)
		return sync.apply(ctx, explicit)
	}
	if column.force {
		return sync.apply(ctx, explicit)
	}

	if _, err := sync.tx.Exec(ctx, "SAVEPOINT pgxext_alter_type"); err != nil {
		return err
	}
	if _, err := sync.tx.Exec(ctx, alter); err != nil {
		if pgErr, ok := pgxext.IsPostgresError(err); !ok || pgErr.Code != datatypeMismatch {
			return fmt.Errorf("migration: %s: %w", alter, err)
		}
		if _, err := sync.tx.Exec(ctx, "ROLLBACK TO SAVEPOINT pgxext_alter_type"); err != nil {
			return err
		}
		if !isString(source.base) {
			return fmt.Errorf(`%w: %s.%s from %s to %s has no assignment cast, and an explicit cast can alter values; set migrate:"force" to apply it`,
				ErrLossyChange, model.name(), column.name, from, to)
		}
		return sync.apply(ctx, explicit)
	}
	sync.plan.add(alter)
	_, err := sync.tx.Exec(ctx, "RELEASE SAVEPOINT pgxext_alter_type")
	return err
}

// probeColumns creates the model's columns in a temporary table and returns
// them as the catalog normalizes them.
func (sync *synchronizer) probeColumns(ctx context.Context, model tableModel) (map[string]liveColumn, error) {
	definitions := make([]string, len(model.columns))
	for index, column := range model.columns {
		definitions[index] = column.definition(sync.names)
	}
	columns, err := probe(ctx, sync, definitions, func() ([]liveColumn, error) {
		return readColumns(ctx, sync.tx, probeTable)
	})
	if err != nil {
		return nil, err
	}
	probed := map[string]liveColumn{}
	for _, column := range columns {
		probed[column.name] = column
	}
	return probed, nil
}

// constraints replaces and adds the constraints of every table once all
// tables and columns exist. Changed foreign keys are dropped first and
// foreign keys are added last, so keys may reference tables in any order.
func (sync *synchronizer) constraints(ctx context.Context, models []tableModel) error {
	type change struct {
		model      tableModel
		live       []liveConstraint
		desired    []constraintModel
		normalized map[string]string
	}
	changes := make([]change, len(models))
	for index, model := range models {
		live, err := readConstraints(ctx, sync.tx, model.sqlName(sync.names))
		if err != nil {
			return err
		}
		desired := model.constraints(sync.names)
		normalized, err := sync.normalizeConstraints(ctx, model, desired, true)
		if err != nil {
			return err
		}
		changes[index] = change{model: model, live: live, desired: desired, normalized: normalized}
	}

	steps := []struct{ foreign, add bool }{{true, false}, {false, false}, {false, true}, {true, true}}
	for _, step := range steps {
		if step.foreign && step.add {
			for _, model := range models {
				if err := sync.indexes(ctx, model); err != nil {
					return err
				}
			}
		}
		for _, change := range changes {
			table := "ALTER TABLE " + change.model.sqlName(sync.names)
			for _, constraint := range change.desired {
				if (constraint.kind == "f") != step.foreign {
					continue
				}
				index := slices.IndexFunc(change.live, func(live liveConstraint) bool { return live.name == constraint.name })
				missing := index < 0
				differs := !missing && change.live[index].definition != change.normalized[constraint.name]
				name := sync.names.quote(constraint.name)
				var err error
				switch {
				case !step.add && differs:
					err = sync.apply(ctx, table+" DROP CONSTRAINT "+name)
				case step.add && (missing || differs):
					err = sync.apply(ctx, table+" ADD CONSTRAINT "+name+" "+constraint.definition)
				}
				if err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// normalizeConstraints returns each declared constraint's definition as
// pg_get_constraintdef renders it: primary key, unique and check constraints
// through a probe table of the model's columns, foreign keys by rendering the
// referenced table as the catalog writes it. Before the tables exist (strict
// false) a foreign key to a missing table has no definition, and a probe that
// fails (a check naming a column the run renames) leaves the local
// constraints without one, so they count as changed.
func (sync *synchronizer) normalizeConstraints(ctx context.Context, model tableModel, desired []constraintModel, strict bool) (map[string]string, error) {
	normalized := map[string]string{}
	var definitions []string
	for _, column := range model.columns {
		definitions = append(definitions, sync.names.quote(column.name)+" "+column.typeSQL(sync.names))
	}
	local := false
	for _, constraint := range desired {
		if constraint.kind != "f" {
			definitions = append(definitions, "CONSTRAINT "+sync.names.quote(constraint.name)+" "+constraint.definition)
			local = true
			continue
		}
		target, exists, err := relationName(ctx, sync.tx, sync.names.path(constraint.references.table))
		switch {
		case err != nil:
			return nil, err
		case !exists && strict:
			return nil, fmt.Errorf("migration: %s(%s) references %s, which does not exist", model.name(), strings.Join(constraint.columns, ", "), constraint.references.table)
		case exists:
			normalized[constraint.name] = constraint.references.definition(sync.names, constraint.columns, target)
		}
	}
	if !local {
		return normalized, nil
	}
	read := func() ([]liveConstraint, error) { return readConstraints(ctx, sync.tx, probeTable) }
	var probed []liveConstraint
	var err error
	if strict {
		probed, err = probe(ctx, sync, definitions, read)
	} else {
		probed, err = tolerantProbe(ctx, sync, definitions, read)
	}
	if err != nil {
		return nil, err
	}
	for _, constraint := range probed {
		normalized[constraint.name] = constraint.definition
	}
	return normalized, nil
}

// probe creates the temporary probe table with definitions, reads it and
// drops it. The probe's statements are not part of the plan.
func probe[T any](ctx context.Context, sync *synchronizer, definitions []string, read func() (T, error)) (T, error) {
	var zero T
	if _, err := sync.tx.Exec(ctx, "CREATE TEMP TABLE pgxext_probe ("+strings.Join(definitions, ", ")+")"); err != nil {
		return zero, fmt.Errorf("migration: probe: %w", err)
	}
	result, err := read()
	if _, dropErr := sync.tx.Exec(ctx, "DROP TABLE "+probeTable); err == nil {
		err = dropErr
	}
	return result, err
}

// tolerantProbe runs probe in a savepoint and returns a zero result when the
// probe table cannot be created.
func tolerantProbe[T any](ctx context.Context, sync *synchronizer, definitions []string, read func() (T, error)) (T, error) {
	var zero T
	if _, err := sync.tx.Exec(ctx, "SAVEPOINT pgxext_probe"); err != nil {
		return zero, err
	}
	result, err := probe(ctx, sync, definitions, read)
	if err != nil {
		if _, rollbackErr := sync.tx.Exec(ctx, "ROLLBACK TO SAVEPOINT pgxext_probe"); rollbackErr != nil {
			return zero, rollbackErr
		}
		return zero, nil
	}
	_, err = sync.tx.Exec(ctx, "RELEASE SAVEPOINT pgxext_probe")
	return result, err
}

// boolOrder orders false before true.
func boolOrder(left, right bool) int {
	switch {
	case left == right:
		return 0
	case !left:
		return -1
	default:
		return 1
	}
}

// WithStrictTypes recreates enums when declared labels are removed or reordered.
func WithStrictTypes() Option { return func(migrator *Migrator) { migrator.strictTypes = true } }

// WithLockKey selects the advisory lock shared by cooperating migrators.
func WithLockKey(key string) Option { return func(migrator *Migrator) { migrator.lockKey = key } }
