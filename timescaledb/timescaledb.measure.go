package timescaledb

import (
	"fmt"
	"slices"
	"strings"
)

type aggregateKind uint8

const (
	aggregateCount aggregateKind = iota + 1
	aggregateSum
	aggregateAvg
	aggregateMin
	aggregateMax
	aggregateFirst
	aggregateLast
	aggregateTrusted
)

type fillMode uint8

const (
	fillNull fillMode = iota
	fillLOCF
	fillInterpolate
)

// Measure is an aliased aggregate expression. Its fields are private so SQL
// can only be produced by safe constructors or TrustedMeasure.
type Measure struct {
	kind               aggregateKind
	columns            []Column
	trusted            TrustedExpression
	alias              Alias
	fill               fillMode
	treatNullAsMissing bool
	previous           TrustedExpression
	next               TrustedExpression
}

// Count returns COUNT(*) when called without a column and COUNT(column) when
// called with exactly one column.
func Count(columns ...Column) Measure {
	return Measure{kind: aggregateCount, columns: slices.Clone(columns)}
}

// Sum returns SUM(column).
func Sum(column Column) Measure {
	return Measure{kind: aggregateSum, columns: []Column{column}}
}

// Avg returns AVG(column).
func Avg(column Column) Measure {
	return Measure{kind: aggregateAvg, columns: []Column{column}}
}

// Min returns MIN(column).
func Min(column Column) Measure {
	return Measure{kind: aggregateMin, columns: []Column{column}}
}

// Max returns MAX(column).
func Max(column Column) Measure {
	return Measure{kind: aggregateMax, columns: []Column{column}}
}

// First returns TimescaleDB first(value, time).
func First(value, timeColumn Column) Measure {
	return Measure{kind: aggregateFirst, columns: []Column{value, timeColumn}}
}

// Last returns TimescaleDB last(value, time).
func Last(value, timeColumn Column) Measure {
	return Measure{kind: aggregateLast, columns: []Column{value, timeColumn}}
}

// TrustedMeasure wraps an advanced aggregate expression supplied by static,
// trusted application code. Never use request input.
func TrustedMeasure(expression TrustedExpression) Measure {
	return Measure{kind: aggregateTrusted, trusted: expression}
}

// As sets the required output alias.
func (measure Measure) As(alias Alias) Measure {
	measure.alias = alias
	return measure
}

// LOCF selects last-observation-carried-forward gap filling for this measure.
// treatNullAsMissing is passed to TimescaleDB's locf function.
func (measure Measure) LOCF(treatNullAsMissing bool) Measure {
	measure.fill = fillLOCF
	measure.treatNullAsMissing = treatNullAsMissing
	return measure
}

// Interpolate selects numeric linear interpolation for this measure. The
// aggregate expression must return a Timescale-supported numeric type.
func (measure Measure) Interpolate() Measure {
	measure.fill = fillInterpolate
	return measure
}

// PreviousLookup sets the optional static lookup expression used before the
// first gap. LOCF expects a scalar; interpolation expects a (time,value) row.
func (measure Measure) PreviousLookup(expression TrustedExpression) Measure {
	measure.previous = expression
	return measure
}

// NextLookup sets the optional static (time,value) lookup expression used by
// interpolation after the final known value.
func (measure Measure) NextLookup(expression TrustedExpression) Measure {
	measure.next = expression
	return measure
}

func (measure Measure) validate() error {
	if err := measure.alias.validate(); err != nil {
		return err
	}
	switch measure.kind {
	case aggregateCount:
		if len(measure.columns) > 1 {
			return fmt.Errorf("timescaledb: count accepts zero or one column")
		}
	case aggregateSum, aggregateAvg, aggregateMin, aggregateMax:
		if len(measure.columns) != 1 {
			return fmt.Errorf("timescaledb: aggregate requires one column")
		}
	case aggregateFirst, aggregateLast:
		if len(measure.columns) != 2 {
			return fmt.Errorf("timescaledb: first/last requires value and time columns")
		}
	case aggregateTrusted:
		if err := validateTrusted("measure expression", measure.trusted); err != nil {
			return err
		}
	default:
		return fmt.Errorf("timescaledb: unsupported measure")
	}
	for _, column := range measure.columns {
		if err := column.validate(); err != nil {
			return err
		}
	}
	if measure.previous != "" {
		if err := validateTrusted("previous lookup expression", measure.previous); err != nil {
			return err
		}
		if measure.fill == fillNull {
			return fmt.Errorf("timescaledb: previous lookup requires LOCF or interpolation")
		}
	}
	if measure.next != "" {
		if err := validateTrusted("next lookup expression", measure.next); err != nil {
			return err
		}
	}
	if measure.next != "" && measure.fill != fillInterpolate {
		return fmt.Errorf("timescaledb: next lookup is supported only for interpolation")
	}
	if measure.fill != fillLOCF && measure.treatNullAsMissing {
		return fmt.Errorf("timescaledb: treat_null_as_missing requires LOCF")
	}
	return nil
}

func (measure Measure) aggregateSQL() (string, error) {
	if err := measure.validate(); err != nil {
		return "", err
	}
	quoted := make([]string, len(measure.columns))
	for index, column := range measure.columns {
		value, err := column.quoted()
		if err != nil {
			return "", err
		}
		quoted[index] = value
	}
	switch measure.kind {
	case aggregateCount:
		if len(quoted) == 0 {
			return "COUNT(*)", nil
		}
		return "COUNT(" + quoted[0] + ")", nil
	case aggregateSum:
		return "SUM(" + quoted[0] + ")", nil
	case aggregateAvg:
		return "AVG(" + quoted[0] + ")", nil
	case aggregateMin:
		return "MIN(" + quoted[0] + ")", nil
	case aggregateMax:
		return "MAX(" + quoted[0] + ")", nil
	case aggregateFirst:
		return "first(" + quoted[0] + ", " + quoted[1] + ")", nil
	case aggregateLast:
		return "last(" + quoted[0] + ", " + quoted[1] + ")", nil
	case aggregateTrusted:
		return strings.TrimSpace(string(measure.trusted)), nil
	default:
		return "", fmt.Errorf("timescaledb: unsupported measure")
	}
}

func (measure Measure) selectSQL(gapfill bool) (string, error) {
	aggregate, err := measure.aggregateSQL()
	if err != nil {
		return "", err
	}
	if !gapfill && measure.fill != fillNull {
		return "", fmt.Errorf("timescaledb: filled measure requires gapfill")
	}
	if gapfill {
		switch measure.fill {
		case fillNull:
		case fillLOCF:
			parts := []string{aggregate}
			if measure.previous != "" {
				parts = append(parts, "prev => ("+strings.TrimSpace(string(measure.previous))+")")
			}
			if measure.treatNullAsMissing {
				parts = append(parts, "treat_null_as_missing => TRUE")
			}
			aggregate = "locf(" + strings.Join(parts, ", ") + ")"
		case fillInterpolate:
			parts := []string{aggregate}
			if measure.previous != "" {
				parts = append(parts, "prev => ("+strings.TrimSpace(string(measure.previous))+")")
			}
			if measure.next != "" {
				parts = append(parts, "next => ("+strings.TrimSpace(string(measure.next))+")")
			}
			aggregate = "interpolate(" + strings.Join(parts, ", ") + ")"
		default:
			return "", fmt.Errorf("timescaledb: unsupported fill mode")
		}
	}
	alias, err := measure.alias.quoted()
	if err != nil {
		return "", err
	}
	return aggregate + " AS " + alias, nil
}
