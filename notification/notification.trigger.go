package notification

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/0x626f/pgxext"
)

// Notification builds trigger-based PostgreSQL notifications.
type Notification struct {
	table      string
	eventName  string
	operations []Operation
	rowID      string
	props      []PayloadProperty
}

// NewNotification creates a notification for table and channel.
func NewNotification(table, eventName string) *Notification {
	return &Notification{
		table:      table,
		eventName:  eventName,
		operations: []Operation{Insert, Update, Delete},
		rowID:      "id",
	}
}

// On sets the operations that emit notifications.
func (notification *Notification) On(operations ...Operation) *Notification {
	notification.operations = slices.Clone(operations)
	return notification
}

// WithRowIDColumn sets the rowId source column.
func (notification *Notification) WithRowIDColumn(column string) *Notification {
	notification.rowID = column
	return notification
}

// WithPayloadProperties sets the emitted JSON fields.
func (notification *Notification) WithPayloadProperties(props ...PayloadProperty) *Notification {
	notification.props = slices.Clone(props)
	return notification
}

// EmptyPayload emits "{}".
func (notification *Notification) EmptyPayload() *Notification {
	notification.props = nil
	return notification
}

// BuildSQL builds trigger installation SQL.
func (notification *Notification) BuildSQL() (string, error) {
	qualifiedTable, err := quoteQualifiedIdentifier(notification.table)
	if err != nil {
		return "", err
	}
	if _, err := quoteIdentifier(notification.eventName); err != nil {
		return "", err
	}
	if err := validateIdentifier(notification.rowID); err != nil {
		return "", err
	}
	if len(notification.operations) == 0 {
		return "", fmt.Errorf("notification: at least one operation is required")
	}

	fnName := triggerFunctionName(notification.table, notification.eventName)
	triggerName := triggerName(notification.table, notification.eventName)
	quotedFn, err := quoteIdentifier(fnName)
	if err != nil {
		return "", err
	}
	quotedTrigger, err := quoteIdentifier(triggerName)
	if err != nil {
		return "", err
	}
	ops, err := operationsSQL(notification.operations)
	if err != nil {
		return "", err
	}
	payloadSQL, err := notification.payloadSQL()
	if err != nil {
		return "", err
	}

	return fmt.Sprintf(`CREATE OR REPLACE FUNCTION %s()
RETURNS trigger AS $$
DECLARE
	payload jsonb;
BEGIN
	payload := %s;
	PERFORM pg_notify(%s, payload::text);
	RETURN COALESCE(NEW, OLD);
END;
$$ LANGUAGE plpgsql;

DROP TRIGGER IF EXISTS %s ON %s;
CREATE TRIGGER %s
AFTER %s ON %s
FOR EACH ROW EXECUTE FUNCTION %s();`,
		quotedFn,
		payloadSQL,
		sqlLiteral(notification.eventName),
		quotedTrigger,
		qualifiedTable,
		quotedTrigger,
		ops,
		qualifiedTable,
		quotedFn,
	), nil
}

// DropSQL builds trigger removal SQL.
func (notification *Notification) DropSQL() (string, error) {
	qualifiedTable, err := quoteQualifiedIdentifier(notification.table)
	if err != nil {
		return "", err
	}
	fnName := triggerFunctionName(notification.table, notification.eventName)
	triggerName := triggerName(notification.table, notification.eventName)
	quotedFn, err := quoteIdentifier(fnName)
	if err != nil {
		return "", err
	}
	quotedTrigger, err := quoteIdentifier(triggerName)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("DROP TRIGGER IF EXISTS %s ON %s;\nDROP FUNCTION IF EXISTS %s();", quotedTrigger, qualifiedTable, quotedFn), nil
}

// Apply installs the notification trigger.
func (notification *Notification) Apply(ctx context.Context, ds *pgxext.DataSource) error {
	sql, err := notification.BuildSQL()
	if err != nil {
		return err
	}
	_, err = ds.Exec(ctx, sql)
	return err
}

func (notification *Notification) payloadSQL() (string, error) {
	if len(notification.props) == 0 {
		return "'{}'::jsonb", nil
	}
	parts := make([]string, 0, len(notification.props)*2)
	seen := make(map[PayloadProperty]struct{}, len(notification.props))
	for _, prop := range notification.props {
		if _, ok := seen[prop]; ok {
			continue
		}
		seen[prop] = struct{}{}
		value, err := notification.payloadValue(prop)
		if err != nil {
			return "", err
		}
		parts = append(parts, sqlLiteral(string(prop)), value)
	}
	return "jsonb_build_object(" + strings.Join(parts, ", ") + ")", nil
}

func (notification *Notification) payloadValue(prop PayloadProperty) (string, error) {
	switch prop {
	case FromState:
		return "CASE WHEN TG_OP IN ('UPDATE', 'DELETE') THEN to_jsonb(OLD) ELSE NULL END", nil
	case ToState:
		return "CASE WHEN TG_OP IN ('INSERT', 'UPDATE') THEN to_jsonb(NEW) ELSE NULL END", nil
	case TableName:
		return "TG_TABLE_NAME", nil
	case RowID:
		if err := validateIdentifier(notification.rowID); err != nil {
			return "", err
		}
		return fmt.Sprintf("CASE WHEN TG_OP = 'DELETE' THEN to_jsonb(OLD)->%s ELSE to_jsonb(NEW)->%s END", sqlLiteral(notification.rowID), sqlLiteral(notification.rowID)), nil
	case CreatedAt:
		return "to_jsonb(clock_timestamp())", nil
	default:
		return "", fmt.Errorf("notification: unknown payload property %q", prop)
	}
}

func operationsSQL(operations []Operation) (string, error) {
	parts := make([]string, len(operations))
	for i, op := range operations {
		switch op {
		case Insert, Update, Delete:
			parts[i] = string(op)
		default:
			return "", fmt.Errorf("notification: unsupported operation %q", op)
		}
	}
	return strings.Join(parts, " OR "), nil
}

func triggerFunctionName(table, eventName string) string {
	return "pgxext_notify_" + sanitizeName(table) + "_" + sanitizeName(eventName)
}

func triggerName(table, eventName string) string {
	return "pgxext_notify_" + sanitizeName(table) + "_" + sanitizeName(eventName) + "_trg"
}

func sanitizeName(value string) string {
	value = strings.ReplaceAll(value, ".", "_")
	var sb strings.Builder
	for _, r := range value {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '_' {
			sb.WriteRune(r)
		}
	}
	if sb.Len() == 0 {
		return "event"
	}
	return sb.String()
}
