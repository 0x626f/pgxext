package timescaledb

import (
	"context"
	"fmt"
	"strings"

	"github.com/0x626f/pgxext"
)

type hypertableOptions struct {
	chunkInterval        Interval
	chunkIntervalSet     bool
	ifNotExists          bool
	createDefaultIndexes bool
	migrateData          bool
	hashColumn           Column
	hashPartitions       int
	columnstore          *ColumnstoreSettings
}

// Hypertable converts an existing PostgreSQL table with the generalized stable
// create_hypertable API.
type Hypertable struct {
	relation   Relation
	timeColumn Column
	options    hypertableOptions
}

// NewHypertable creates an existing-table conversion builder. It does not
// create the underlying application table.
func NewHypertable(relation Relation, timeColumn Column) *Hypertable {
	return &Hypertable{
		relation:   relation,
		timeColumn: timeColumn,
		options:    hypertableOptions{createDefaultIndexes: true},
	}
}

func (hypertable *Hypertable) Relation() Relation { return hypertable.relation }

func (hypertable *Hypertable) ChunkInterval(interval Interval) *Hypertable {
	hypertable.options.chunkInterval = interval
	hypertable.options.chunkIntervalSet = true
	return hypertable
}

func (hypertable *Hypertable) IfNotExists() *Hypertable {
	hypertable.options.ifNotExists = true
	return hypertable
}

func (hypertable *Hypertable) CreateDefaultIndexes(enabled bool) *Hypertable {
	hypertable.options.createDefaultIndexes = enabled
	return hypertable
}

func (hypertable *Hypertable) MigrateExistingData() *Hypertable {
	hypertable.options.migrateData = true
	return hypertable
}

// HashDimension adds an opt-in secondary hash dimension. Extra dimensions are
// generally useful only for parallel I/O across multiple tablespaces and
// should not be the default.
func (hypertable *Hypertable) HashDimension(column Column, partitions int) *Hypertable {
	hypertable.options.hashColumn = column
	hypertable.options.hashPartitions = partitions
	return hypertable
}

func (hypertable *Hypertable) Columnstore(settings ColumnstoreSettings) *Hypertable {
	copy := settings
	hypertable.options.columnstore = &copy
	return hypertable
}

// BuildSQL returns conversion SQL suitable for an application migration.
// Conversion is intentionally not presented as reversible.
func (hypertable *Hypertable) BuildSQL() (string, error) {
	if err := validateHypertableOptions(hypertable.relation, hypertable.timeColumn, hypertable.options); err != nil {
		return "", err
	}
	regclass, _ := hypertable.relation.regclassText()
	dimension := "by_range(" + sqlLiteral(string(hypertable.timeColumn))
	if hypertable.options.chunkIntervalSet {
		interval, _ := hypertable.options.chunkInterval.SQL()
		dimension += ", " + interval
	}
	dimension += ")"
	statements := []string{fmt.Sprintf(
		"SELECT create_hypertable(%s::regclass, %s, create_default_indexes => %s, if_not_exists => %s, migrate_data => %s);",
		sqlLiteral(regclass), dimension, boolSQL(hypertable.options.createDefaultIndexes), boolSQL(hypertable.options.ifNotExists), boolSQL(hypertable.options.migrateData),
	)}
	if hypertable.options.hashColumn != "" {
		statements = append(statements, fmt.Sprintf(
			"SELECT add_dimension(%s::regclass, by_hash(%s, %d), if_not_exists => %s);",
			sqlLiteral(regclass), sqlLiteral(string(hypertable.options.hashColumn)), hypertable.options.hashPartitions, boolSQL(hypertable.options.ifNotExists),
		))
	}
	if hypertable.options.columnstore != nil {
		alter, err := BuildEnableHypertableColumnstoreSQL(hypertable.relation, *hypertable.options.columnstore)
		if err != nil {
			return "", err
		}
		statements = append(statements, alter)
	}
	return strings.Join(statements, "\n"), nil
}

func (hypertable *Hypertable) Apply(ctx context.Context, db *pgxext.DataSource) error {
	sql, err := hypertable.BuildSQL()
	if err != nil {
		return fmt.Errorf("timescaledb: build hypertable conversion for %s: %w", relationContext(hypertable.relation), err)
	}
	if ctx == nil {
		return fmt.Errorf("timescaledb: convert hypertable %s: nil context", relationContext(hypertable.relation))
	}
	if db == nil {
		return fmt.Errorf("timescaledb: convert hypertable %s: nil DataSource", relationContext(hypertable.relation))
	}
	if hypertable.options.columnstore != nil {
		if _, err := requireCapability(ctx, db, "columnstore"); err != nil {
			return fmt.Errorf("timescaledb: convert hypertable %s: %w", relationContext(hypertable.relation), err)
		}
	}
	if _, err := db.Exec(ctx, sql); err != nil {
		return fmt.Errorf("timescaledb: convert hypertable %s: %w", relationContext(hypertable.relation), err)
	}
	return nil
}

// HypertableTable creates a new application-defined table using TimescaleDB
// 2.20's modern CREATE TABLE storage options.
type HypertableTable struct {
	relation   Relation
	timeColumn Column
	definition TrustedExpression
	options    hypertableOptions
}

// NewHypertableTable creates a modern CREATE TABLE builder. definition is a
// trusted, static column/constraint definition owned by the application.
func NewHypertableTable(relation Relation, timeColumn Column, definition TrustedExpression) *HypertableTable {
	return &HypertableTable{
		relation: relation, timeColumn: timeColumn, definition: definition,
		options: hypertableOptions{createDefaultIndexes: true},
	}
}

func (table *HypertableTable) Relation() Relation { return table.relation }

func (table *HypertableTable) ChunkInterval(interval Interval) *HypertableTable {
	table.options.chunkInterval, table.options.chunkIntervalSet = interval, true
	return table
}

func (table *HypertableTable) IfNotExists() *HypertableTable {
	table.options.ifNotExists = true
	return table
}

func (table *HypertableTable) CreateDefaultIndexes(enabled bool) *HypertableTable {
	table.options.createDefaultIndexes = enabled
	return table
}

func (table *HypertableTable) HashDimension(column Column, partitions int) *HypertableTable {
	table.options.hashColumn, table.options.hashPartitions = column, partitions
	return table
}

func (table *HypertableTable) Columnstore(settings ColumnstoreSettings) *HypertableTable {
	copy := settings
	table.options.columnstore = &copy
	return table
}

// BuildSQL returns modern CREATE TABLE SQL and, when configured, a stable
// add_dimension statement for secondary hash partitioning.
func (table *HypertableTable) BuildSQL() (string, error) {
	if err := validateHypertableOptions(table.relation, table.timeColumn, table.options); err != nil {
		return "", err
	}
	if table.options.migrateData {
		return "", fmt.Errorf("timescaledb: migrate_data is not valid for a new table")
	}
	if err := validateTrusted("table definition", table.definition); err != nil {
		return "", err
	}
	relation, _ := table.relation.quoted()
	options := []string{
		"tsdb.hypertable",
		"tsdb.partition_column = " + sqlLiteral(string(table.timeColumn)),
		"tsdb.create_default_indexes = " + boolSQL(table.options.createDefaultIndexes),
	}
	if table.options.chunkIntervalSet {
		value, _ := table.options.chunkInterval.optionText()
		options = append(options, "tsdb.chunk_interval = "+sqlLiteral(value))
	}
	if table.options.columnstore != nil {
		segmentBy, orderBy, err := table.options.columnstore.optionValues()
		if err != nil {
			return "", err
		}
		if segmentBy != "" {
			options = append(options, "tsdb.segmentby = "+sqlLiteral(segmentBy))
		}
		if orderBy != "" {
			options = append(options, "tsdb.orderby = "+sqlLiteral(orderBy))
		}
	}
	prefix := "CREATE TABLE "
	if table.options.ifNotExists {
		prefix += "IF NOT EXISTS "
	}
	statements := []string{fmt.Sprintf("%s%s (\n%s\n) WITH (\n  %s\n);", prefix, relation, strings.TrimSpace(string(table.definition)), strings.Join(options, ",\n  "))}
	if table.options.hashColumn != "" {
		regclass, _ := table.relation.regclassText()
		statements = append(statements, fmt.Sprintf(
			"SELECT add_dimension(%s::regclass, by_hash(%s, %d), if_not_exists => %s);",
			sqlLiteral(regclass), sqlLiteral(string(table.options.hashColumn)), table.options.hashPartitions, boolSQL(table.options.ifNotExists),
		))
	}
	return strings.Join(statements, "\n"), nil
}

func (table *HypertableTable) Apply(ctx context.Context, db *pgxext.DataSource) error {
	sql, err := table.BuildSQL()
	if err != nil {
		return fmt.Errorf("timescaledb: build modern hypertable %s: %w", relationContext(table.relation), err)
	}
	if ctx == nil {
		return fmt.Errorf("timescaledb: create modern hypertable %s: nil context", relationContext(table.relation))
	}
	if db == nil {
		return fmt.Errorf("timescaledb: create modern hypertable %s: nil DataSource", relationContext(table.relation))
	}
	if _, err := requireCapability(ctx, db, "modern hypertable CREATE TABLE"); err != nil {
		return fmt.Errorf("timescaledb: create modern hypertable %s: %w", relationContext(table.relation), err)
	}
	if _, err := db.Exec(ctx, sql); err != nil {
		return fmt.Errorf("timescaledb: create modern hypertable %s: %w", relationContext(table.relation), err)
	}
	return nil
}

func validateHypertableOptions(relation Relation, timeColumn Column, options hypertableOptions) error {
	if err := relation.validate(); err != nil {
		return err
	}
	if err := timeColumn.validate(); err != nil {
		return err
	}
	if options.chunkIntervalSet {
		if err := options.chunkInterval.Validate(); err != nil {
			return fmt.Errorf("timescaledb: invalid chunk interval: %w", err)
		}
	}
	if options.hashColumn != "" {
		if err := options.hashColumn.validate(); err != nil {
			return err
		}
		if options.hashPartitions <= 0 {
			return fmt.Errorf("timescaledb: hash partition count must be positive")
		}
	} else if options.hashPartitions != 0 {
		return fmt.Errorf("timescaledb: hash partition column is required")
	}
	if options.columnstore != nil {
		if err := options.columnstore.validate(); err != nil {
			return err
		}
	}
	return nil
}

// SetChunkIntervalSQL returns migration-safe SQL. Changing a chunk interval
// affects only chunks created after the change.
func SetChunkIntervalSQL(relation Relation, interval Interval) (string, error) {
	regclass, err := relation.regclassText()
	if err != nil {
		return "", err
	}
	value, err := interval.SQL()
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("SELECT set_chunk_time_interval(%s::regclass, %s);", sqlLiteral(regclass), value), nil
}

// SetChunkInterval changes the interval for future chunks only.
func SetChunkInterval(ctx context.Context, db *pgxext.DataSource, relation Relation, interval Interval) error {
	if _, err := SetChunkIntervalSQL(relation, interval); err != nil {
		return fmt.Errorf("timescaledb: set chunk interval for %s: %w", relationContext(relation), err)
	}
	if ctx == nil {
		return fmt.Errorf("timescaledb: set chunk interval for %s: nil context", relationContext(relation))
	}
	if db == nil {
		return fmt.Errorf("timescaledb: set chunk interval for %s: nil DataSource", relationContext(relation))
	}
	isHypertable, err := IsHypertable(ctx, db, relation)
	if err != nil {
		return fmt.Errorf("timescaledb: set chunk interval for %s: %w", relationContext(relation), err)
	}
	if !isHypertable {
		return fmt.Errorf("timescaledb: set chunk interval for %s: %w", relationContext(relation), ErrNotHypertable)
	}
	regclass, _ := relation.regclassText()
	value, _ := interval.pgValue()
	if _, err := db.Exec(ctx, `SELECT set_chunk_time_interval($1::regclass, $2::interval)`, regclass, value); err != nil {
		return fmt.Errorf("timescaledb: set chunk interval for %s: %w", relationContext(relation), err)
	}
	return nil
}

// IsHypertable checks the documented hypertables information view.
func IsHypertable(ctx context.Context, db *pgxext.DataSource, relation Relation) (bool, error) {
	regclass, err := relation.regclassText()
	if err != nil {
		return false, fmt.Errorf("timescaledb: inspect hypertable %s: %w", relationContext(relation), err)
	}
	if ctx == nil {
		return false, fmt.Errorf("timescaledb: inspect hypertable %s: nil context", relationContext(relation))
	}
	if db == nil {
		return false, fmt.Errorf("timescaledb: inspect hypertable %s: nil DataSource", relationContext(relation))
	}
	rows, err := db.Query(ctx, `
SELECT EXISTS (
  SELECT 1
  FROM timescaledb_information.hypertables h
  WHERE format('%I.%I', h.hypertable_schema, h.hypertable_name)::regclass = to_regclass($1)
)`, regclass)
	if err != nil {
		return false, fmt.Errorf("timescaledb: inspect hypertable %s: %w", relationContext(relation), err)
	}
	defer closeRows(rows)
	if !rows.Next() {
		if err := rows.Err(); err != nil {
			return false, fmt.Errorf("timescaledb: inspect hypertable %s: %w", relationContext(relation), err)
		}
		return false, fmt.Errorf("timescaledb: inspect hypertable %s: no result", relationContext(relation))
	}
	var result bool
	if err := rows.Scan(&result); err != nil {
		return false, fmt.Errorf("timescaledb: inspect hypertable %s: %w", relationContext(relation), err)
	}
	return result, nil
}
