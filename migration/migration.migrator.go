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

// Migrator synchronizes tables with entities. Every run is one transaction:
// it either applies the whole plan or nothing.
type Migrator struct {
	source  *pgxext.DataSource
	sqlFile string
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
	migrator := &Migrator{source: source}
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
func (migrator *Migrator) Up(ctx context.Context, entities ...repository.IEntity) error {
	_, err := migrator.run(ctx, entities, (*synchronizer).up, true)
	return err
}

// Down drops the foreign keys between the entities' tables, then the tables
// in reverse order, and then the enum types they declared that no column uses
// any more. Schemas are kept. A foreign key of a table outside the run that
// references one of the tables makes Down fail.
func (migrator *Migrator) Down(ctx context.Context, entities ...repository.IEntity) error {
	_, err := migrator.run(ctx, entities, (*synchronizer).down, true)
	return err
}

// PlanUp returns the SQL that Up would run, running it in a transaction that
// is rolled back.
func (migrator *Migrator) PlanUp(ctx context.Context, entities ...repository.IEntity) (*Plan, error) {
	return migrator.run(ctx, entities, (*synchronizer).up, false)
}

// PlanDown returns the SQL that Down would run, running it in a transaction
// that is rolled back.
func (migrator *Migrator) PlanDown(ctx context.Context, entities ...repository.IEntity) (*Plan, error) {
	return migrator.run(ctx, entities, (*synchronizer).down, false)
}

func (migrator *Migrator) run(
	ctx context.Context,
	entities []repository.IEntity,
	direction func(*synchronizer, context.Context, []tableModel) error,
	commit bool,
) (*Plan, error) {
	models, err := newTableModels(entities)
	if err != nil {
		return nil, err
	}
	if migrator.source == nil {
		return nil, ErrNilDataSource
	}
	tx, err := migrator.source.NewTransaction(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()

	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext($1))`, lockKey); err != nil {
		return nil, err
	}
	sync := &synchronizer{tx: tx, plan: &Plan{}}
	if err := direction(sync, ctx, models); err != nil {
		return nil, err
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

// newTableModels maps every entity, rejecting two entities of one table and
// one enum type declared with different labels.
func newTableModels(entities []repository.IEntity) ([]tableModel, error) {
	models := make([]tableModel, 0, len(entities))
	enums := map[string][]string{}
	for _, entity := range entities {
		model, err := newTableModel(entity)
		if err != nil {
			return nil, err
		}
		if slices.ContainsFunc(models, func(other tableModel) bool { return other.name() == model.name() }) {
			return nil, fmt.Errorf("%w: table %s is mapped by two entities", ErrInvalidEntity, model.name())
		}
		for _, enum := range model.enums() {
			if labels, ok := enums[enum.qualifiedName()]; ok && !slices.Equal(labels, enum.labels) {
				return nil, fmt.Errorf("%w: %s is declared as %v and %v", ErrEnumConflict, enum.qualifiedName(), labels, enum.labels)
			}
			enums[enum.qualifiedName()] = enum.labels
		}
		models = append(models, model)
	}
	return models, nil
}

// synchronizer runs one migration in tx, recording every changing statement.
type synchronizer struct {
	tx   pgx.Tx
	plan *Plan
	// replaced are the renamed enum types to drop once their columns moved
	// to the recreated type.
	replaced []string
	// restore are foreign keys of tables outside the run that were dropped
	// because a column they reference changes type; they are added back as
	// they were once the columns changed.
	restore []liveConstraint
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
	if err := sync.enums(ctx, models); err != nil {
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
	for _, constraint := range sync.restore {
		if err := sync.apply(ctx, "ALTER TABLE "+constraint.table+" ADD CONSTRAINT "+constraint.name+" "+constraint.definition); err != nil {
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

// down drops the foreign keys between the entities' tables, so the tables
// can be dropped in any order, then the tables in reverse order and the enum
// types no column uses any more.
func (sync *synchronizer) down(ctx context.Context, models []tableModel) error {
	existing := map[string]bool{}
	var present []tableModel
	for _, model := range models {
		name, exists, err := relationName(ctx, sync.tx, model.name())
		if err != nil {
			return err
		}
		if exists {
			existing[name] = true
			present = append(present, model)
		}
	}
	for _, model := range present {
		live, err := readConstraints(ctx, sync.tx, model.name())
		if err != nil {
			return err
		}
		for _, constraint := range live {
			if constraint.kind == "f" && constraint.target != constraint.table && existing[constraint.target] {
				if err := sync.apply(ctx, "ALTER TABLE "+model.name()+" DROP CONSTRAINT "+constraint.name); err != nil {
					return err
				}
			}
		}
	}
	for _, model := range slices.Backward(present) {
		if err := sync.apply(ctx, "DROP TABLE "+model.name()); err != nil {
			return err
		}
	}
	dropped := map[string]bool{}
	for _, model := range models {
		for _, enum := range model.enums() {
			name := enum.qualifiedName()
			if dropped[name] {
				continue
			}
			dropped[name] = true
			_, exists, err := readEnum(ctx, sync.tx, name)
			if err != nil {
				return err
			}
			if !exists {
				continue
			}
			used, err := typeInUse(ctx, sync.tx, name)
			if err != nil {
				return err
			}
			if !used {
				if err := sync.apply(ctx, "DROP TYPE "+name); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// schemas creates the schemas of the tables that do not exist yet.
func (sync *synchronizer) schemas(ctx context.Context, models []tableModel) error {
	seen := map[string]bool{}
	for _, model := range models {
		if model.schema == "" || seen[model.schema] {
			continue
		}
		seen[model.schema] = true
		exists, err := schemaExists(ctx, sync.tx, model.schema)
		if err != nil {
			return err
		}
		if !exists {
			if err := sync.apply(ctx, "CREATE SCHEMA "+model.schema); err != nil {
				return err
			}
		}
	}
	return nil
}

// enums creates missing enum types and appends new labels. A type whose
// labels were removed or reordered, or whose new labels a default or check
// uses, is renamed and recreated; its columns move to the new type when their
// tables synchronize, and the old type is dropped last.
func (sync *synchronizer) enums(ctx context.Context, models []tableModel) error {
	seen := map[string]bool{}
	for _, model := range models {
		for _, enum := range model.enums() {
			name := enum.qualifiedName()
			if seen[name] {
				continue
			}
			seen[name] = true
			if err := sync.enum(ctx, enum, models); err != nil {
				return err
			}
		}
	}
	return nil
}

func (sync *synchronizer) enum(ctx context.Context, enum enumModel, models []tableModel) error {
	name := enum.qualifiedName()
	labels, exists, err := readEnum(ctx, sync.tx, name)
	if err != nil {
		return err
	}
	switch {
	case !exists:
		return sync.apply(ctx, "CREATE TYPE "+name+" AS ENUM ("+enum.labelsSQL()+")")
	case slices.Equal(labels, enum.labels):
		return nil
	case len(labels) < len(enum.labels) && slices.Equal(labels, enum.labels[:len(labels)]) &&
		!slices.ContainsFunc(enum.labels[len(labels):], func(label string) bool { return labelReferenced(models, label) }):
		for _, label := range enum.labels[len(labels):] {
			if err := sync.apply(ctx, "ALTER TYPE "+name+" ADD VALUE "+quoteLiteral(label)); err != nil {
				return err
			}
		}
		return nil
	default:
		replaced := enum.name + "_replaced"
		replaced = replaced[:min(len(replaced), maxIdentifier)]
		if err := sync.apply(ctx, "ALTER TYPE "+name+" RENAME TO "+replaced); err != nil {
			return err
		}
		sync.replaced = append(sync.replaced, repository.QualifiedName(enum.schema, replaced))
		return sync.apply(ctx, "CREATE TYPE "+name+" AS ENUM ("+enum.labelsSQL()+")")
	}
}

// labelReferenced reports whether a default or check of any model writes
// label as a literal. A label that ALTER TYPE … ADD VALUE adds cannot be used
// in the same transaction (SQLSTATE 55P04), so such a type is recreated.
func labelReferenced(models []tableModel, label string) bool {
	literal := quoteLiteral(label)
	for _, model := range models {
		for _, column := range model.columns {
			if strings.Contains(column.defaultSQL, literal) || strings.Contains(column.check, literal) {
				return true
			}
		}
	}
	return false
}

// release drops, before any column changes, the constraints that would stand
// in the way: those the entities no longer declare, those whose definition
// changes, and those that cover or reference a column whose type changes,
// including foreign keys of other tables. Foreign keys go first, across every
// table, so a key never outlives the constraint it depends on. The
// constraints phase adds the declared constraints back; foreign keys of
// tables outside the run are restored as they were.
func (sync *synchronizer) release(ctx context.Context, models []tableModel) error {
	type table struct {
		name        string
		changed     map[string]bool
		referencing []liveConstraint
	}
	var tables []table
	managed := map[string]bool{}
	var drops []liveConstraint
	seen := map[string]bool{}
	drop := func(constraint liveConstraint) bool {
		key := constraint.table + "\x00" + constraint.name
		if seen[key] {
			return false
		}
		seen[key] = true
		drops = append(drops, constraint)
		return true
	}

	for _, model := range models {
		name, exists, err := relationName(ctx, sync.tx, model.name())
		if err != nil {
			return err
		}
		if !exists {
			continue
		}
		managed[name] = true
		changed, err := sync.changedColumns(ctx, model)
		if err != nil {
			return err
		}
		desired := model.constraints()
		normalized, err := sync.normalizeConstraints(ctx, model, desired, false)
		if err != nil {
			return err
		}
		live, err := readConstraints(ctx, sync.tx, model.name())
		if err != nil {
			return err
		}
		for _, constraint := range live {
			declared := slices.ContainsFunc(desired, func(wanted constraintModel) bool { return wanted.name == constraint.name })
			retyped := slices.ContainsFunc(constraint.columns, func(column string) bool { return changed[column] }) ||
				constraint.target == name && slices.ContainsFunc(constraint.referenced, func(column string) bool { return changed[column] })
			if !declared || normalized[constraint.name] != constraint.definition || retyped {
				drop(constraint)
			}
		}
		referencing, err := readReferencingKeys(ctx, sync.tx, model.name())
		if err != nil {
			return err
		}
		tables = append(tables, table{name: name, changed: changed, referencing: referencing})
	}
	for _, item := range tables {
		for _, constraint := range item.referencing {
			if !slices.ContainsFunc(constraint.referenced, func(column string) bool { return item.changed[column] }) {
				continue
			}
			if drop(constraint) && !managed[constraint.table] {
				sync.restore = append(sync.restore, constraint)
			}
		}
	}

	slices.SortStableFunc(drops, func(left, right liveConstraint) int {
		return boolOrder(left.kind != "f", right.kind != "f")
	})
	for _, constraint := range drops {
		if err := sync.apply(ctx, "ALTER TABLE "+constraint.table+" DROP CONSTRAINT "+constraint.name); err != nil {
			return err
		}
	}
	return nil
}

// changedColumns returns the live names of the existing table's columns whose
// type the entity changes; a renamed column is found by its previous name.
func (sync *synchronizer) changedColumns(ctx context.Context, model tableModel) (map[string]bool, error) {
	columns, err := readColumns(ctx, sync.tx, model.name())
	if err != nil {
		return nil, err
	}
	live := map[string]liveColumn{}
	for _, column := range columns {
		live[column.name] = column
	}
	probed, err := sync.probeColumns(ctx, model)
	if err != nil {
		return nil, err
	}
	changed := map[string]bool{}
	for _, column := range model.columns {
		current, ok := live[column.name]
		if !ok && column.was != "" {
			current, ok = live[column.was]
		}
		if ok && current.sqlType != probed[column.name].sqlType {
			changed[current.name] = true
		}
	}
	return changed, nil
}

// table creates a missing table with its columns and non-foreign-key
// constraints, or synchronizes the columns of an existing one.
func (sync *synchronizer) table(ctx context.Context, model tableModel) error {
	exists, err := tableExists(ctx, sync.tx, model.name())
	if err != nil {
		return err
	}
	if exists {
		return sync.columns(ctx, model)
	}
	var parts []string
	for _, column := range model.columns {
		parts = append(parts, column.definition())
	}
	for _, constraint := range model.constraints() {
		if constraint.kind != "f" {
			parts = append(parts, "CONSTRAINT "+constraint.name+" "+constraint.definition)
		}
	}
	return sync.apply(ctx, "CREATE TABLE "+model.name()+" ("+strings.Join(parts, ", ")+")")
}

// columns renames, drops, adds and alters the columns of an existing table.
func (sync *synchronizer) columns(ctx context.Context, model tableModel) error {
	columns, err := readColumns(ctx, sync.tx, model.name())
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
	table := "ALTER TABLE " + model.name()

	for _, column := range model.columns {
		_, current := live[column.name]
		previous, renamed := live[column.was]
		if column.was == "" || current || !renamed {
			continue
		}
		if err := sync.apply(ctx, table+" RENAME COLUMN "+column.was+" TO "+column.name); err != nil {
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
			if err := sync.apply(ctx, table+" DROP COLUMN "+column.name); err != nil {
				return err
			}
		}
	}
	for _, column := range model.columns {
		current, ok := live[column.name]
		if !ok {
			if err := sync.apply(ctx, table+" ADD COLUMN "+column.definition()); err != nil {
				return err
			}
			continue
		}
		if err := sync.alterColumn(ctx, model.name(), column, current, probed[column.name]); err != nil {
			return err
		}
	}
	return nil
}

// alterColumn changes current into wanted, the column as the probe normalized
// it: the type first, then identity is dropped, the default and nullability
// change, and identity is added last, once the column has no default and is
// NOT NULL as identity requires.
func (sync *synchronizer) alterColumn(ctx context.Context, table string, column columnModel, current, wanted liveColumn) error {
	alter := "ALTER TABLE " + table + " ALTER COLUMN " + column.name
	if current.sqlType != wanted.sqlType {
		if reason, lossy := lossyConversion(current.sqlType, wanted.sqlType); lossy && !column.force {
			return fmt.Errorf(`%w: %s.%s from %s to %s: %s; set migrate:"force" to apply it`,
				ErrLossyChange, table, column.name, current.sqlType, wanted.sqlType, reason)
		}
		if current.defaultSQL != "" {
			if err := sync.apply(ctx, alter+" DROP DEFAULT"); err != nil {
				return err
			}
			current.defaultSQL = ""
		}
		if err := sync.alterType(ctx, table, column, current.sqlType, wanted.sqlType); err != nil {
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
// Enum targets convert through text, whose input rejects unknown labels.
func (sync *synchronizer) alterType(ctx context.Context, table string, column columnModel, from, to string) error {
	alter := "ALTER TABLE " + table + " ALTER COLUMN " + column.name
	explicit := alter + " TYPE " + column.sqlType + " USING " + column.name + "::" + column.sqlType
	if column.enum != nil {
		explicit = alter + " TYPE " + column.sqlType + " USING " + column.name + "::text::" + column.sqlType
	}
	if column.force || column.enum != nil {
		return sync.apply(ctx, explicit)
	}

	assignment := alter + " TYPE " + column.sqlType
	if _, err := sync.tx.Exec(ctx, "SAVEPOINT pgxext_alter_type"); err != nil {
		return err
	}
	if _, err := sync.tx.Exec(ctx, assignment); err != nil {
		if pgErr, ok := pgxext.IsPostgresError(err); !ok || pgErr.Code != datatypeMismatch {
			return fmt.Errorf("migration: %s: %w", assignment, err)
		}
		if _, err := sync.tx.Exec(ctx, "ROLLBACK TO SAVEPOINT pgxext_alter_type"); err != nil {
			return err
		}
		if !stringTypes[parseTypeName(from).base] {
			return fmt.Errorf(`%w: %s.%s from %s to %s has no assignment cast, and an explicit cast can alter values; set migrate:"force" to apply it`,
				ErrLossyChange, table, column.name, from, to)
		}
		return sync.apply(ctx, explicit)
	}
	sync.plan.add(assignment)
	_, err := sync.tx.Exec(ctx, "RELEASE SAVEPOINT pgxext_alter_type")
	return err
}

// probeColumns creates the model's columns in a temporary table and returns
// them as the catalog normalizes them.
func (sync *synchronizer) probeColumns(ctx context.Context, model tableModel) (map[string]liveColumn, error) {
	definitions := make([]string, len(model.columns))
	for index, column := range model.columns {
		definitions[index] = column.definition()
	}
	columns, err := probe(sync, ctx, definitions, func() ([]liveColumn, error) {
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
		live, err := readConstraints(ctx, sync.tx, model.name())
		if err != nil {
			return err
		}
		desired := model.constraints()
		normalized, err := sync.normalizeConstraints(ctx, model, desired, true)
		if err != nil {
			return err
		}
		changes[index] = change{model: model, live: live, desired: desired, normalized: normalized}
	}

	steps := []struct{ foreign, add bool }{{true, false}, {false, false}, {false, true}, {true, true}}
	for _, step := range steps {
		for _, change := range changes {
			table := "ALTER TABLE " + change.model.name()
			for _, constraint := range change.desired {
				if (constraint.kind == "f") != step.foreign {
					continue
				}
				index := slices.IndexFunc(change.live, func(live liveConstraint) bool { return live.name == constraint.name })
				missing := index < 0
				differs := !missing && change.live[index].definition != change.normalized[constraint.name]
				var err error
				switch {
				case !step.add && differs:
					err = sync.apply(ctx, table+" DROP CONSTRAINT "+constraint.name)
				case step.add && (missing || differs):
					err = sync.apply(ctx, table+" ADD CONSTRAINT "+constraint.name+" "+constraint.definition)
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
// through a probe table, foreign keys by rendering the referenced table as the
// catalog writes it. Before the tables exist (strict false) a foreign key to a
// missing table has no definition, so it counts as changed.
func (sync *synchronizer) normalizeConstraints(ctx context.Context, model tableModel, desired []constraintModel, strict bool) (map[string]string, error) {
	normalized := map[string]string{}
	var definitions []string
	for _, column := range model.columns {
		definitions = append(definitions, column.name+" "+column.sqlType)
	}
	for _, column := range model.columns {
		if column.references == nil {
			continue
		}
		target, exists, err := relationName(ctx, sync.tx, column.references.table)
		switch {
		case err != nil:
			return nil, err
		case !exists && strict:
			return nil, fmt.Errorf("migration: %s.%s references %s, which does not exist", model.name(), column.name, column.references.table)
		case exists:
			normalized[constraintName(model.table, column.name, "fkey")] = column.references.definition(column.name, target)
		}
	}
	local := false
	for _, constraint := range desired {
		if constraint.kind != "f" {
			definitions = append(definitions, "CONSTRAINT "+constraint.name+" "+constraint.definition)
			local = true
		}
	}
	if !local {
		return normalized, nil
	}
	probed, err := probe(sync, ctx, definitions, func() ([]liveConstraint, error) {
		return readConstraints(ctx, sync.tx, probeTable)
	})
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
func probe[T any](sync *synchronizer, ctx context.Context, definitions []string, read func() (T, error)) (T, error) {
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
