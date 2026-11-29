package migration

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
)

// columnTag is a parsed migrate tag.
type columnTag struct {
	sqlType    string
	enum       *enumModel
	primary    bool
	unique     bool
	nullable   bool
	notNull    bool
	identity   bool
	force      bool
	soft       bool
	defaultSQL string
	check      string
	references *reference
	onDelete   string
	onUpdate   string
	was        string
}

var (
	identifierPattern = regexp.MustCompile(`^[a-z_][a-z0-9_]*$`)
	referencePattern  = regexp.MustCompile(`^([a-z_][a-z0-9_]*(?:\.[a-z_][a-z0-9_]*)?)\(([a-z_][a-z0-9_]*)\)$`)
	// referenceTablePattern is a referenced table: name or schema.name.
	referenceTablePattern = regexp.MustCompile(`^[a-z_][a-z0-9_]*(?:\.[a-z_][a-z0-9_]*)?$`)
	// sqlTypePattern is the grammar of a type name, the same as repository's
	// Cast: precision, varying, time zone and interval fields are the only words
	// after the name, and modifiers take only digits.
	sqlTypePattern    = regexp.MustCompile(`(?i)^(?:[a-z_][a-z0-9_]*\.)?[a-z_][a-z0-9_]*(?: (?:precision|varying))?(?:\(\d+(?: ?, ?\d+)?\))?(?: (?:with|without) time zone)?(?: (?:year|month|day|hour|minute|second)(?: to (?:month|hour|minute|second))?(?:\(\d+\))?)?(?:\[\d*\])*$`)
	referentialAction = []string{"CASCADE", "RESTRICT", "SET NULL", "SET DEFAULT", "NO ACTION"}
)

// parseTag parses the options of a migrate tag.
func parseTag(tag string) (columnTag, error) {
	var parsed columnTag
	for _, option := range splitOptions(tag) {
		key, value, hasValue := strings.Cut(option, ":")
		key, value = strings.TrimSpace(key), strings.TrimSpace(value)
		if key == "" {
			continue
		}
		switch key {
		case "pk", "unique", "null", "notnull", "identity", "force", "soft":
			if hasValue {
				return columnTag{}, fmt.Errorf("%w: %s takes no value", ErrInvalidTag, key)
			}
		default:
			if value == "" {
				return columnTag{}, fmt.Errorf("%w: %s needs a value", ErrInvalidTag, key)
			}
		}
		switch key {
		case "type":
			if err := parsed.parseType(value); err != nil {
				return columnTag{}, err
			}
		case "pk":
			parsed.primary = true
		case "unique":
			parsed.unique = true
		case "null":
			parsed.nullable = true
		case "notnull":
			parsed.notNull = true
		case "identity":
			parsed.identity = true
		case "force":
			parsed.force = true
		case "soft":
			parsed.soft = true
		case "default":
			parsed.defaultSQL = value
		case "check":
			parsed.check = value
		case "references":
			match := referencePattern.FindStringSubmatch(value)
			if match == nil {
				return columnTag{}, fmt.Errorf("%w: references %q is not <table>(<column>)", ErrInvalidTag, value)
			}
			parsed.references = &reference{table: match[1], columns: []string{match[2]}}
		case "on_delete", "on_update":
			action := strings.ToUpper(strings.Join(strings.Fields(value), " "))
			if !slices.Contains(referentialAction, action) {
				return columnTag{}, fmt.Errorf("%w: %s %q is not a referential action", ErrInvalidTag, key, value)
			}
			if key == "on_delete" {
				parsed.onDelete = action
			} else {
				parsed.onUpdate = action
			}
		case "was":
			if !identifierPattern.MatchString(value) {
				return columnTag{}, fmt.Errorf("%w: was %q is not a lowercase identifier", ErrInvalidTag, value)
			}
			parsed.was = value
		default:
			return columnTag{}, fmt.Errorf("%w: unknown option %q", ErrInvalidTag, key)
		}
	}
	switch {
	case parsed.nullable && (parsed.notNull || parsed.primary):
		return columnTag{}, fmt.Errorf("%w: null conflicts with notnull and pk", ErrInvalidTag)
	case parsed.force && parsed.soft:
		return columnTag{}, fmt.Errorf("%w: force conflicts with soft", ErrInvalidTag)
	case parsed.identity && parsed.defaultSQL != "":
		return columnTag{}, fmt.Errorf("%w: identity conflicts with default", ErrInvalidTag)
	case parsed.references == nil && (parsed.onDelete != "" || parsed.onUpdate != ""):
		return columnTag{}, fmt.Errorf("%w: on_delete and on_update need references", ErrInvalidTag)
	}
	if parsed.references != nil {
		parsed.references.onDelete, parsed.references.onUpdate = parsed.onDelete, parsed.onUpdate
	}
	return parsed, nil
}

// parseType parses a SQL type, or an enum literal type name[A,B,…].
func (parsed *columnTag) parseType(value string) error {
	if name, rest, ok := strings.Cut(value, "["); ok && name != "" && strings.HasSuffix(rest, "]") && rest != "]" {
		name = strings.TrimSpace(name)
		if !referenceTablePattern.MatchString(name) {
			return fmt.Errorf("%w: enum name %q is not a lowercase identifier", ErrInvalidTag, name)
		}
		var labels []string
		for label := range strings.SplitSeq(strings.TrimSuffix(rest, "]"), ",") {
			label = strings.TrimSpace(label)
			if unquoted, ok := strings.CutPrefix(label, "'"); ok {
				label, _ = strings.CutSuffix(unquoted, "'")
			}
			if label == "" || slices.Contains(labels, label) {
				return fmt.Errorf("%w: enum %s has an empty or repeated label", ErrInvalidTag, name)
			}
			labels = append(labels, label)
		}
		schema, local, qualified := strings.Cut(name, ".")
		if !qualified {
			local, schema = schema, ""
		}
		parsed.enum = &enumModel{schema: schema, name: local, labels: labels}
		return nil
	}
	if !sqlTypePattern.MatchString(value) {
		return fmt.Errorf("%w: type %q", ErrInvalidTag, value)
	}
	parsed.sqlType = value
	return nil
}

// splitOptions splits a tag at the semicolons outside single quotes.
func splitOptions(tag string) []string {
	var options []string
	quoted := false
	start := 0
	for index, character := range tag {
		switch {
		case character == '\'':
			quoted = !quoted
		case character == ';' && !quoted:
			options = append(options, tag[start:index])
			start = index + 1
		}
	}
	return append(options, tag[start:])
}
