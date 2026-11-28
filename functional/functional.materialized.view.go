package functional

import (
	"context"
	"fmt"
	"strings"

	"github.com/0x626f/pgxext"
)

// MaterializedView builds CREATE MATERIALIZED VIEW statements.
type MaterializedView struct {
	name          string
	query         string
	ifNotExists   bool
	withData      bool
	withDataSet   bool
	storageParams []string
	tablespace    string
}

// NewMaterializedView creates a materialized view builder.
func NewMaterializedView(name string) *MaterializedView {
	return &MaterializedView{name: name, withData: true}
}

// IfNotExists emits CREATE MATERIALIZED VIEW IF NOT EXISTS.
func (view *MaterializedView) IfNotExists() *MaterializedView {
	view.ifNotExists = true
	return view
}

// As sets the SELECT query backing the materialized view.
func (view *MaterializedView) As(query string) *MaterializedView {
	view.query = query
	return view
}

// WithNoData creates the materialized view without populating it.
func (view *MaterializedView) WithNoData() *MaterializedView {
	view.withData = false
	view.withDataSet = true
	return view
}

// WithData creates the materialized view and populates it.
func (view *MaterializedView) WithData() *MaterializedView {
	view.withData = true
	view.withDataSet = true
	return view
}

// WithStorageParameter adds a WITH storage parameter.
func (view *MaterializedView) WithStorageParameter(name, value string) *MaterializedView {
	view.storageParams = append(view.storageParams, name+" = "+value)
	return view
}

// InTablespace adds TABLESPACE.
func (view *MaterializedView) InTablespace(name string) *MaterializedView {
	view.tablespace = name
	return view
}

// BuildSQL builds CREATE MATERIALIZED VIEW SQL.
func (view *MaterializedView) BuildSQL() (string, error) {
	name, err := quoteQualifiedIdentifier(view.name)
	if err != nil {
		return "", err
	}
	if err := validateSQLFragment("materialized view query", view.query); err != nil {
		return "", err
	}

	var sb strings.Builder
	sb.WriteString("CREATE MATERIALIZED VIEW ")
	if view.ifNotExists {
		sb.WriteString("IF NOT EXISTS ")
	}
	sb.WriteString(name)

	if len(view.storageParams) > 0 {
		params := make([]string, len(view.storageParams))
		for i, param := range view.storageParams {
			name, value, ok := strings.Cut(param, " = ")
			if !ok || validateIdentifier(name) != nil || validateDefinitionFragment("storage parameter value", value) != nil {
				return "", fmt.Errorf("database: invalid storage parameter %q", param)
			}
			params[i] = name + " = " + value
		}
		fmt.Fprintf(&sb, "\nWITH (%s)", strings.Join(params, ", "))
	}

	if view.tablespace != "" {
		tablespace, err := quoteIdentifier(view.tablespace)
		if err != nil {
			return "", err
		}
		fmt.Fprintf(&sb, "\nTABLESPACE %s", tablespace)
	}

	fmt.Fprintf(&sb, " AS\n%s", strings.TrimSpace(view.query))
	if view.withDataSet && !view.withData {
		sb.WriteString("\nWITH NO DATA")
	} else {
		sb.WriteString("\nWITH DATA")
	}
	sb.WriteByte(';')
	return sb.String(), nil
}

// DropSQL builds DROP MATERIALIZED VIEW SQL.
func (view *MaterializedView) DropSQL(ifExists bool) (string, error) {
	name, err := quoteQualifiedIdentifier(view.name)
	if err != nil {
		return "", err
	}
	if ifExists {
		return fmt.Sprintf("DROP MATERIALIZED VIEW IF EXISTS %s;", name), nil
	}
	return fmt.Sprintf("DROP MATERIALIZED VIEW %s;", name), nil
}

// RefreshSQL builds REFRESH MATERIALIZED VIEW SQL.
func (view *MaterializedView) RefreshSQL(concurrently bool, withData bool) (string, error) {
	name, err := quoteQualifiedIdentifier(view.name)
	if err != nil {
		return "", err
	}
	var sb strings.Builder
	sb.WriteString("REFRESH MATERIALIZED VIEW ")
	if concurrently {
		sb.WriteString("CONCURRENTLY ")
	}
	sb.WriteString(name)
	if withData {
		sb.WriteString(" WITH DATA")
	} else {
		sb.WriteString(" WITH NO DATA")
	}
	sb.WriteByte(';')
	return sb.String(), nil
}

// Apply creates the materialized view.
func (view *MaterializedView) Apply(ctx context.Context, ds *pgxext.DataSource) error {
	sql, err := view.BuildSQL()
	if err != nil {
		return err
	}
	_, err = ds.Exec(ctx, sql)
	return err
}

// Drop drops the materialized view.
func (view *MaterializedView) Drop(ctx context.Context, ds *pgxext.DataSource, ifExists bool) error {
	sql, err := view.DropSQL(ifExists)
	if err != nil {
		return err
	}
	_, err = ds.Exec(ctx, sql)
	return err
}

// Refresh refreshes the materialized view.
func (view *MaterializedView) Refresh(ctx context.Context, ds *pgxext.DataSource, concurrently bool, withData bool) error {
	sql, err := view.RefreshSQL(concurrently, withData)
	if err != nil {
		return err
	}
	_, err = ds.Exec(ctx, sql)
	return err
}
