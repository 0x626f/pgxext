package timescaledb

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/0x626f/pgxext"
	"github.com/jackc/pgx/v5"
)

// FrameQuery builds a typed, bounded time_bucket or time_bucket_gapfill query.
type FrameQuery[T any] struct {
	source     Relation
	timeColumn Column
	bucket     bucketConfig
	dimensions []Column
	measures   []Measure
	predicates []Predicate
	start      time.Time
	end        time.Time
	rangeSet   bool
	gapfill    bool
	ascending  bool
}

// NewFrameQuery creates a frame query. Bucket and Between are required before
// Build or Execute.
func NewFrameQuery[T any](source Relation, timeColumn Column) *FrameQuery[T] {
	return &FrameQuery[T]{source: source, timeColumn: timeColumn, ascending: true}
}

func (query *FrameQuery[T]) Bucket(width Interval) *FrameQuery[T] {
	query.bucket.width = width
	return query
}

func (query *FrameQuery[T]) Dimension(column Column) *FrameQuery[T] {
	query.dimensions = append(query.dimensions, column)
	return query
}

func (query *FrameQuery[T]) Measure(measures ...Measure) *FrameQuery[T] {
	query.measures = append(query.measures, measures...)
	return query
}

// Between sets the required half-open time range [start,end).
func (query *FrameQuery[T]) Between(start, end time.Time) *FrameQuery[T] {
	query.start = start
	query.end = end
	query.rangeSet = true
	return query
}

func (query *FrameQuery[T]) Where(predicates ...Predicate) *FrameQuery[T] {
	query.predicates = append(query.predicates, predicates...)
	return query
}

// GapFill emits time_bucket_gapfill. Missing measures remain NULL unless that
// measure explicitly selects LOCF or interpolation.
func (query *FrameQuery[T]) GapFill() *FrameQuery[T] {
	query.gapfill = true
	return query
}

func (query *FrameQuery[T]) Timezone(timezone string) *FrameQuery[T] {
	query.bucket.timezone = timezone
	return query
}

func (query *FrameQuery[T]) Origin(origin time.Time) *FrameQuery[T] {
	value := origin
	query.bucket.origin = &value
	return query
}

// Offset sets a fixed, non-zero bucket offset. FixedInterval may contain a
// negative duration here even though negative widths are invalid.
func (query *FrameQuery[T]) Offset(offset Interval) *FrameQuery[T] {
	query.bucket.offset = offset
	query.bucket.offsetSet = true
	return query
}

func (query *FrameQuery[T]) OrderAscending() *FrameQuery[T] {
	query.ascending = true
	return query
}

func (query *FrameQuery[T]) OrderDescending() *FrameQuery[T] {
	query.ascending = false
	return query
}

// Build validates the query and returns deterministic SQL and parameter args.
func (query *FrameQuery[T]) Build() (string, []any, error) {
	gapfill := query.gapfill
	for _, measure := range query.measures {
		if measure.fill != fillNull {
			gapfill = true
		}
	}
	if err := query.validate(gapfill); err != nil {
		return "", nil, err
	}
	relation, _ := query.source.quoted()
	timeColumn, _ := query.timeColumn.quoted()
	args := make([]any, 0, 3+len(query.predicates))
	bucket, err := query.bucket.parameterizedSQL(timeColumn, gapfill, &args)
	if err != nil {
		return "", nil, err
	}
	selects := []string{bucket + ` AS "bucket"`}
	for _, dimension := range query.dimensions {
		quoted, _ := dimension.quoted()
		selects = append(selects, quoted)
	}
	for _, measure := range query.measures {
		value, err := measure.selectSQL(gapfill)
		if err != nil {
			return "", nil, err
		}
		selects = append(selects, value)
	}
	args = append(args, query.start, query.end)
	wheres := []string{
		fmt.Sprintf("%s >= $%d::timestamptz", timeColumn, len(args)-1),
		fmt.Sprintf("%s < $%d::timestamptz", timeColumn, len(args)),
	}
	for _, predicate := range query.predicates {
		clause, err := predicate.sql(&args)
		if err != nil {
			return "", nil, err
		}
		wheres = append(wheres, clause)
	}
	groups := make([]string, 1+len(query.dimensions))
	orders := make([]string, len(groups))
	direction := "ASC"
	if !query.ascending {
		direction = "DESC"
	}
	for index := range groups {
		groups[index] = fmt.Sprintf("%d", index+1)
		orders[index] = fmt.Sprintf("%d %s", index+1, direction)
	}
	sql := "SELECT " + strings.Join(selects, ", ") +
		"\nFROM " + relation +
		"\nWHERE " + strings.Join(wheres, "\n  AND ") +
		"\nGROUP BY " + strings.Join(groups, ", ") +
		"\nORDER BY " + strings.Join(orders, ", ")
	return sql, args, nil
}

func (query *FrameQuery[T]) validate(gapfill bool) error {
	if err := query.source.validate(); err != nil {
		return err
	}
	if err := query.timeColumn.validate(); err != nil {
		return err
	}
	if err := query.bucket.validate(gapfill); err != nil {
		return err
	}
	if !query.rangeSet {
		if gapfill {
			return fmt.Errorf("timescaledb: bounded Between range is required for gapfill")
		}
		return fmt.Errorf("timescaledb: Between range is required")
	}
	if !query.start.Before(query.end) {
		return fmt.Errorf("timescaledb: frame range start must be before end")
	}
	if len(query.measures) == 0 {
		return fmt.Errorf("timescaledb: at least one measure is required")
	}
	seenDimensions := make(map[Column]struct{}, len(query.dimensions))
	seenOutputs := map[string]struct{}{"bucket": {}}
	for _, dimension := range query.dimensions {
		if err := dimension.validate(); err != nil {
			return err
		}
		if _, exists := seenDimensions[dimension]; exists {
			return fmt.Errorf("timescaledb: duplicate dimension %q", dimension)
		}
		seenDimensions[dimension] = struct{}{}
		name := string(dimension)
		if _, exists := seenOutputs[name]; exists {
			return fmt.Errorf("timescaledb: duplicate output name %q", name)
		}
		seenOutputs[name] = struct{}{}
	}
	for _, measure := range query.measures {
		if err := measure.validate(); err != nil {
			return err
		}
		name := string(measure.alias)
		if _, exists := seenOutputs[name]; exists {
			return fmt.Errorf("timescaledb: duplicate measure alias %q", name)
		}
		seenOutputs[name] = struct{}{}
	}
	for _, predicate := range query.predicates {
		if _, err := predicate.sql(new([]any)); err != nil {
			return err
		}
	}
	return nil
}

// Execute runs the built query and collects rows using
// pgx.RowToAddrOfStructByName. A successful empty query returns a non-nil slice.
func (query *FrameQuery[T]) Execute(ctx context.Context, db *pgxext.DataSource) ([]*T, error) {
	sql, args, err := query.Build()
	if err != nil {
		return nil, fmt.Errorf("timescaledb: build frame query for %s: %w", relationContext(query.source), err)
	}
	if ctx == nil {
		return nil, fmt.Errorf("timescaledb: execute frame query for %s: nil context", relationContext(query.source))
	}
	if db == nil {
		return nil, fmt.Errorf("timescaledb: execute frame query for %s: nil DataSource", relationContext(query.source))
	}
	rows, err := db.Query(ctx, sql, args...)
	if err != nil {
		return nil, fmt.Errorf("timescaledb: execute frame query for %s: %w", relationContext(query.source), err)
	}
	result, err := pgx.CollectRows(rows, pgx.RowToAddrOfStructByName[T])
	if err != nil {
		return nil, fmt.Errorf("timescaledb: collect frame query for %s: %w", relationContext(query.source), err)
	}
	if result == nil {
		result = make([]*T, 0)
	}
	return result, nil
}
