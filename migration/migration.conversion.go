package migration

import (
	"fmt"
	"strconv"
	"strings"
)

// sqlTypeName is a type as format_type renders it, split into its base name,
// its modifiers and its array dimensions: "numeric(20,2)[]" is numeric with
// modifiers [20 2] and one dimension.
type sqlTypeName struct {
	base       string
	modifiers  []int
	dimensions int
}

// parseTypeName splits a format_type rendering. Modifiers that are not
// numbers are ignored.
func parseTypeName(rendered string) sqlTypeName {
	var name sqlTypeName
	rendered = strings.TrimSpace(rendered)
	for {
		trimmed, ok := strings.CutSuffix(rendered, "[]")
		if !ok {
			break
		}
		rendered = trimmed
		name.dimensions++
	}
	if head, rest, ok := strings.Cut(rendered, "("); ok {
		if inside, tail, ok := strings.Cut(rest, ")"); ok {
			for modifier := range strings.SplitSeq(inside, ",") {
				if value, err := strconv.Atoi(strings.TrimSpace(modifier)); err == nil {
					name.modifiers = append(name.modifiers, value)
				}
			}
			rendered = head + tail
		}
	}
	name.base = strings.Join(strings.Fields(rendered), " ")
	return name
}

// modifier returns the index-th modifier, or fallback when it is absent.
func (name sqlTypeName) modifier(index, fallback int) int {
	if index < len(name.modifiers) {
		return name.modifiers[index]
	}
	return fallback
}

var (
	stringTypes  = map[string]bool{"text": true, "character varying": true, "character": true, "name": true}
	integerRanks = map[string]int{"smallint": 1, "integer": 2, "bigint": 3}
	// integerDigits is the decimal digits each integer type needs.
	integerDigits = map[string]int{"smallint": 5, "integer": 10, "bigint": 19}
	floatTypes    = map[string]bool{"real": true, "double precision": true}
	// timeTypes have a fractional-seconds precision, 6 when unset.
	timeTypes = map[string]bool{
		"timestamp with time zone": true, "timestamp without time zone": true,
		"time with time zone": true, "time without time zone": true, "interval": true,
	}
	bitTypes = map[string]bool{"bit": true, "bit varying": true}
)

// lossyConversion reports why converting a column from one type to another,
// both as format_type renders them, can lose or alter stored values without
// an error: shorter strings or bit strings, fewer numeric digits or less
// scale, narrower integers, floating point to exact types or to fewer bits,
// fewer fractional seconds, timestamps to dates or times, intervals to times
// or to fewer fields, times without their zone, and inet to cidr. Conversions
// that fail on values they cannot represent (text to integer, a removed enum
// label) are not lossy: the migration stops instead.
func lossyConversion(from, to string) (string, bool) {
	source, target := parseTypeName(from), parseTypeName(to)
	if source.dimensions != target.dimensions {
		return "", false
	}
	switch {
	case stringTypes[target.base] && target.base != "text" && len(target.modifiers) > 0:
		limit := target.modifiers[0]
		if !stringTypes[source.base] {
			return "", false
		}
		length := source.modifier(0, 0)
		if source.base == "text" || length == 0 || length > limit {
			return fmt.Sprintf("values longer than %d characters are truncated", limit), true
		}

	case bitTypes[target.base] && bitTypes[source.base]:
		if limit := target.modifier(0, 0); limit > 0 && (source.modifier(0, 0) == 0 || source.modifier(0, 0) > limit) {
			return fmt.Sprintf("bit strings longer than %d bits are truncated", limit), true
		}

	case target.base == "numeric":
		if len(target.modifiers) == 0 {
			return "", false
		}
		precision, scale := target.modifier(0, 0), target.modifier(1, 0)
		switch {
		case source.base == "numeric" && len(source.modifiers) == 0:
			return fmt.Sprintf("unbounded numeric values are rounded to numeric(%d,%d)", precision, scale), true
		case source.base == "numeric":
			if scale < source.modifier(1, 0) {
				return fmt.Sprintf("the scale drops from %d to %d digits and values are rounded", source.modifier(1, 0), scale), true
			}
			if precision-scale < source.modifier(0, 0)-source.modifier(1, 0) {
				return fmt.Sprintf("integer digits drop from %d to %d", source.modifier(0, 0)-source.modifier(1, 0), precision-scale), true
			}
		case integerDigits[source.base] > precision-scale:
			return fmt.Sprintf("%s needs %d integer digits and numeric(%d,%d) keeps %d", source.base, integerDigits[source.base], precision, scale, precision-scale), true
		case floatTypes[source.base]:
			return "floating point values are rounded to numeric(" + strconv.Itoa(precision) + "," + strconv.Itoa(scale) + ")", true
		}

	case integerRanks[target.base] > 0:
		switch {
		case integerRanks[source.base] > integerRanks[target.base]:
			return source.base + " values outside the " + target.base + " range are rejected and the type narrows", true
		case source.base == "numeric" && len(source.modifiers) > 0 && source.modifier(1, 0) == 0 &&
			source.modifier(0, 0) < integerDigits[target.base]:
			// Every numeric(p,0) value with fewer digits than the integer's
			// maximum fits.
		case source.base == "numeric" || floatTypes[source.base]:
			return "fractional values are rounded to " + target.base, true
		}

	case target.base == "cidr" && source.base == "inet":
		return "host bits of inet values are masked to the network", true

	case strings.HasPrefix(target.base, "interval ") && strings.HasPrefix(source.base, "interval") && source.base != target.base:
		return "interval fields outside " + strings.TrimPrefix(target.base, "interval ") + " are dropped", true

	case floatTypes[target.base]:
		switch {
		case source.base == "numeric":
			return "numeric values are rounded to " + target.base, true
		case source.base == "double precision" && target.base == "real":
			return "double precision values are rounded to real", true
		case source.base == "bigint", source.base == "integer" && target.base == "real":
			return source.base + " values beyond the " + target.base + " mantissa are rounded", true
		}

	case timeTypes[target.base]:
		switch {
		case timeTypes[source.base] && target.modifier(0, 6) < source.modifier(0, 6):
			return fmt.Sprintf("fractional seconds drop from %d to %d digits", source.modifier(0, 6), target.modifier(0, 6)), true
		case strings.HasPrefix(source.base, "timestamp") && strings.HasPrefix(target.base, "time "):
			return "the date part of timestamps is dropped", true
		case strings.HasPrefix(source.base, "interval") && strings.HasPrefix(target.base, "time "):
			return "the days, months and years of intervals are dropped", true
		case source.base == "time with time zone" && target.base == "time without time zone":
			return "the time zone of times is dropped", true
		}

	case target.base == "date":
		if strings.HasPrefix(source.base, "timestamp") {
			return "the time of day of timestamps is dropped", true
		}
	}
	return "", false
}
