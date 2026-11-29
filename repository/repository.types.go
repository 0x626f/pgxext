// Package repository provides a generic PostgreSQL query builder.
package repository

import (
	"errors"
	"fmt"
	"slices"
	"strings"
)

var (
	// ErrNotFound is returned by One and CollectOne when no row matches.
	ErrNotFound = errors.New("repository: not found")
	// ErrMultipleRows is returned by One and CollectOne when more than one row matches.
	ErrMultipleRows = errors.New("repository: multiple rows")
	// ErrNilDataSource is returned when a statement without a transaction runs
	// on a repository created without a DataSource.
	ErrNilDataSource = errors.New("repository: nil data source")
	// ErrNilTransaction is returned when the transaction passed to an
	// execution method is nil.
	ErrNilTransaction = errors.New("repository: nil transaction")
	// ErrMultipleTransactions is returned when more than one transaction is
	// passed to an execution method.
	ErrMultipleTransactions = errors.New("repository: more than one transaction")
	// ErrInvalidExpression is returned for an Expression whose placeholders do
	// not match its arguments, or whose type or property is not an identifier.
	ErrInvalidExpression = errors.New("repository: invalid expression")
	// ErrInvalidAddress is returned for an entity whose Schema or Table is
	// not an identifier.
	ErrInvalidAddress = errors.New("repository: invalid table address")
)

// ── Operator ─────────────────────────────────────────────────────────────────

// Operator is a SQL comparison operator.
type Operator uint8

const (
	Equals         Operator = iota // =
	NotEquals                      // !=
	Less                           // <
	LessOrEqual                    // <=
	Greater                        // >
	GreaterOrEqual                 // >=
	Like                           // LIKE
	ILike                          // ILIKE
	In                             // IN
	NotIn                          // NOT IN
	IsNull                         // IS NULL
	IsNotNull                      // IS NOT NULL
	RegexMatch                     // ~   (case-sensitive)
	RegexIMatch                    // ~*  (case-insensitive)
	NotRegexMatch                  // !~  (case-sensitive)
	NotRegexIMatch                 // !~* (case-insensitive)
	SimilarTo                      // SIMILAR TO
	NotSimilarTo                   // NOT SIMILAR TO
)

const (
	// Deprecated: use Greater.
	//
	//go:fix inline
	Greeter = Greater
	// Deprecated: use GreaterOrEqual.
	//
	//go:fix inline
	GreeterOrEqual = GreaterOrEqual
)

// operatorStrings maps operators to SQL.
var operatorStrings = [...]string{
	Equals:         "=",
	NotEquals:      "!=",
	Less:           "<",
	LessOrEqual:    "<=",
	Greater:        ">",
	GreaterOrEqual: ">=",
	Like:           "LIKE",
	ILike:          "ILIKE",
	In:             "IN",
	NotIn:          "NOT IN",
	IsNull:         "IS NULL",
	IsNotNull:      "IS NOT NULL",
	RegexMatch:     "~",
	RegexIMatch:    "~*",
	NotRegexMatch:  "!~",
	NotRegexIMatch: "!~*",
	SimilarTo:      "SIMILAR TO",
	NotSimilarTo:   "NOT SIMILAR TO",
}

func (op Operator) String() string {
	if int(op) < len(operatorStrings) {
		return operatorStrings[op]
	}
	return "="
}

// ── JoinType ──────────────────────────────────────────────────────────────────

// JoinType is a SQL JOIN type.
type JoinType uint8

const (
	Inner JoinType = iota
	Left
	Right
	Full
)

// joinTypeStrings maps joins to SQL.
var joinTypeStrings = [...]string{
	Inner: "INNER",
	Left:  "LEFT",
	Right: "RIGHT",
	Full:  "FULL",
}

func (jt JoinType) String() string {
	if int(jt) < len(joinTypeStrings) {
		return joinTypeStrings[jt]
	}
	return "INNER"
}

// ── SortOption ────────────────────────────────────────────────────────────────

// SortOption orders a key, optionally placing nulls explicitly.
type SortOption uint8

const (
	DESC SortOption = iota
	ASC
	ASCNullsFirst
	ASCNullsLast
	DESCNullsFirst
	DESCNullsLast
)

// sortOptionStrings maps sort options to SQL.
var sortOptionStrings = [...]string{
	DESC:           "DESC",
	ASC:            "ASC",
	ASCNullsFirst:  "ASC NULLS FIRST",
	ASCNullsLast:   "ASC NULLS LAST",
	DESCNullsFirst: "DESC NULLS FIRST",
	DESCNullsLast:  "DESC NULLS LAST",
}

func (option SortOption) String() string {
	if int(option) < len(sortOptionStrings) {
		return sortOptionStrings[option]
	}
	return "DESC"
}

// ── Clause types ──────────────────────────────────────────────────────────────

// WhereClause is a WHERE condition: a property comparison, an expression or
// a parenthesized group of clauses.
type WhereClause struct {
	property   Property
	op         Operator
	values     []any
	or         bool
	expression *Expression
	group      []WhereClause
	grouped    bool
}

// JoinClause is a JOIN clause.
type JoinClause struct {
	kind  JoinType
	table string
	alias string
	on    string
	op    Operator
	value string
}

// SetClause is a SET assignment.
type SetClause struct {
	property Property
	value    any
}

// CTEClause is a common table expression.
type CTEClause struct {
	name      string
	query     string
	args      []any
	recursive bool
}

// orderClause is one ORDER BY key.
type orderClause struct {
	property   Property
	expression *Expression
	sort       SortOption
}

// columnExpression is an expression selected under an alias.
type columnExpression struct {
	alias      string
	expression Expression
}

// lockClause is a SELECT row-locking clause: FOR UPDATE [OF …] [SKIP LOCKED].
type lockClause struct {
	strength string
	of       []string
	wait     string
}

func (lock lockClause) validate() error {
	if lock.strength == "" && (len(lock.of) > 0 || lock.wait != "") {
		return errors.New("repository: Of, SkipLocked and NoWait need a lock: ForUpdate, ForNoKeyUpdate, ForShare or ForKeyShare")
	}
	for _, table := range lock.of {
		if !isIdentifier(table) && !isQualifiedProperty(table) {
			return fmt.Errorf("repository: invalid lock table %q", table)
		}
	}
	return nil
}

func (lock lockClause) write(sb *strings.Builder) {
	if lock.strength == "" {
		return
	}
	sb.WriteString(" " + lock.strength)
	if len(lock.of) > 0 {
		sb.WriteString(" OF " + strings.Join(lock.of, ", "))
	}
	if lock.wait != "" {
		sb.WriteString(" " + lock.wait)
	}
}

// returningClause is a RETURNING clause: the listed properties, or every
// mapped property when none are listed.
type returningClause struct {
	enabled     bool
	properties  []Property
	expressions []columnExpression
}

func (returning *returningClause) add(properties []Property) {
	returning.enabled = true
	returning.properties = append(returning.properties, properties...)
}

// require enables the clause, returning every mapped property unless
// properties were listed.
func (returning *returningClause) require() {
	returning.enabled = true
}

// partial reports whether only some properties are returned, so rows are
// scanned leniently.
func (returning returningClause) partial() bool {
	return len(returning.properties) > 0 || len(returning.expressions) > 0
}

// write renders the clause, qualifying properties with table when the
// statement reads other tables.
func (returning returningClause) write(
	sb *strings.Builder,
	table string,
	mapped []Property,
	qualify bool,
	args *[]any,
) error {
	if !returning.enabled {
		return nil
	}
	properties := returning.properties
	if len(properties) == 0 && len(returning.expressions) == 0 {
		properties = mapped
	}
	columns := make([]string, len(properties))
	for index, property := range properties {
		if qualify && !strings.Contains(property, ".") {
			property = table + "." + property
		}
		columns[index] = property
	}
	for _, column := range returning.expressions {
		if !isIdentifier(column.alias) {
			return fmt.Errorf("repository: invalid returning alias %q", column.alias)
		}
		sql, err := column.expression.render(args)
		if err != nil {
			return err
		}
		columns = append(columns, sql+" AS "+column.alias)
	}
	sb.WriteString(" RETURNING " + strings.Join(columns, ", "))
	return nil
}

// fromClause is a table of UPDATE … FROM.
type fromClause struct {
	table string
	alias string
}

func (from fromClause) validate() error {
	if !isIdentifier(from.table) && !isQualifiedProperty(from.table) {
		return fmt.Errorf("repository: invalid FROM table %q", from.table)
	}
	if from.alias != "" && !isIdentifier(from.alias) {
		return fmt.Errorf("repository: invalid FROM alias %q", from.alias)
	}
	return nil
}

func (from fromClause) String() string {
	if from.alias == "" {
		return from.table
	}
	return from.table + " AS " + from.alias
}

func (returning returningClause) referencedProperties() []Property {
	properties := slices.Clone(returning.properties)
	for _, column := range returning.expressions {
		properties = append(properties, column.expression.properties...)
	}
	return properties
}

// IndexMethod is a PostgreSQL index access method. Its zero value uses btree.
type IndexMethod string

const (
	BTree  IndexMethod = "btree"
	Hash   IndexMethod = "hash"
	GIN    IndexMethod = "gin"
	GiST   IndexMethod = "gist"
	BRIN   IndexMethod = "brin"
	SPGiST IndexMethod = "spgist"
)

// NullsOrder controls the placement of null index keys. The zero value uses
// the access method's default.
type NullsOrder string

const (
	NullsFirst NullsOrder = "FIRST"
	NullsLast  NullsOrder = "LAST"
)

// IndexKey declares exactly one column or trusted SQL expression.
type IndexKey struct {
	Column     string
	Expression string
	Descending bool
	Nulls      NullsOrder
	OpClass    string
	Collation  string
}

// TableIndex declares a secondary index. Expressions, predicates and storage
// parameters are trusted application SQL. An empty Name derives a stable name.
type TableIndex struct {
	Name             string
	Keys             []IndexKey
	Unique           bool
	NullsNotDistinct bool
	Method           IndexMethod
	Include          []string
	Where            string
	With             map[string]string
}
