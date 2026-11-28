package functional

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/0x626f/pgxext"
)

// Function builds CREATE FUNCTION statements.
type Function struct {
	name            string
	arguments       []string
	returns         string
	language        string
	body            string
	orReplace       bool
	volatility      Volatility
	securityDefiner bool
	strict          bool
}

// NewFunction creates a function builder.
func NewFunction(name string) *Function {
	return &Function{name: name, language: "plpgsql"}
}

// OrReplace emits CREATE OR REPLACE FUNCTION.
func (function *Function) OrReplace() *Function {
	function.orReplace = true
	return function
}

// WithArguments sets the function arguments.
func (function *Function) WithArguments(args ...string) *Function {
	function.arguments = slices.Clone(args)
	return function
}

// Returns sets the function return type.
func (function *Function) Returns(returnType string) *Function {
	function.returns = returnType
	return function
}

// Language sets the function language.
func (function *Function) Language(language string) *Function {
	function.language = language
	return function
}

// Body sets the function body.
func (function *Function) Body(body string) *Function {
	function.body = body
	return function
}

// WithVolatility sets VOLATILE, STABLE, or IMMUTABLE.
func (function *Function) WithVolatility(volatility Volatility) *Function {
	function.volatility = volatility
	return function
}

// SecurityDefiner emits SECURITY DEFINER.
func (function *Function) SecurityDefiner() *Function {
	function.securityDefiner = true
	return function
}

// Strict emits STRICT.
func (function *Function) Strict() *Function {
	function.strict = true
	return function
}

// BuildSQL builds CREATE FUNCTION SQL.
func (function *Function) BuildSQL() (string, error) {
	name, err := quoteQualifiedIdentifier(function.name)
	if err != nil {
		return "", err
	}
	if err := function.validate(); err != nil {
		return "", err
	}

	var sb strings.Builder
	sb.WriteString("CREATE ")
	if function.orReplace {
		sb.WriteString("OR REPLACE ")
	}
	fmt.Fprintf(&sb, "FUNCTION %s(%s)\nRETURNS %s\nLANGUAGE %s",
		name,
		strings.Join(function.arguments, ", "),
		strings.TrimSpace(function.returns),
		function.language,
	)
	if function.volatility != "" {
		fmt.Fprintf(&sb, "\n%s", function.volatility)
	}
	if function.securityDefiner {
		sb.WriteString("\nSECURITY DEFINER")
	}
	if function.strict {
		sb.WriteString("\nSTRICT")
	}
	body := strings.TrimSpace(function.body)
	quote := dollarQuote(body)
	fmt.Fprintf(&sb, "\nAS %s\n%s\n%s;", quote, body, quote)
	return sb.String(), nil
}

// DropSQL builds DROP FUNCTION SQL.
func (function *Function) DropSQL(ifExists bool) (string, error) {
	name, err := quoteQualifiedIdentifier(function.name)
	if err != nil {
		return "", err
	}
	for _, arg := range function.arguments {
		if err := validateDefinitionFragment("function argument", arg); err != nil {
			return "", err
		}
	}
	if ifExists {
		return fmt.Sprintf("DROP FUNCTION IF EXISTS %s(%s);", name, strings.Join(function.arguments, ", ")), nil
	}
	return fmt.Sprintf("DROP FUNCTION %s(%s);", name, strings.Join(function.arguments, ", ")), nil
}

// Apply creates or replaces the function.
func (function *Function) Apply(ctx context.Context, ds *pgxext.DataSource) error {
	sql, err := function.BuildSQL()
	if err != nil {
		return err
	}
	_, err = ds.Exec(ctx, sql)
	return err
}

// Drop drops the function.
func (function *Function) Drop(ctx context.Context, ds *pgxext.DataSource, ifExists bool) error {
	sql, err := function.DropSQL(ifExists)
	if err != nil {
		return err
	}
	_, err = ds.Exec(ctx, sql)
	return err
}

func (function *Function) validate() error {
	if err := validateDefinitionFragment("function return type", function.returns); err != nil {
		return err
	}
	if err := validateSQLFragment("function body", function.body); err != nil {
		return err
	}
	if err := validateIdentifier(function.language); err != nil {
		return err
	}
	for _, arg := range function.arguments {
		if err := validateDefinitionFragment("function argument", arg); err != nil {
			return err
		}
	}
	switch function.volatility {
	case "", Volatile, Stable, Immutable:
		return nil
	default:
		return fmt.Errorf("database: unsupported volatility %q", function.volatility)
	}
}

func dollarQuote(body string) string {
	quote := "$$"
	for i := 0; strings.Contains(body, quote); i++ {
		quote = fmt.Sprintf("$pgxext%d$", i)
	}
	return quote
}
