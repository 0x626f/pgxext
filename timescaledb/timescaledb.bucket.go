package timescaledb

import (
	"fmt"
	"strings"
	"time"
)

type bucketConfig struct {
	width     Interval
	timezone  string
	origin    *time.Time
	offset    Interval
	offsetSet bool
}

func (config bucketConfig) validate(gapfill bool) error {
	if err := config.width.Validate(); err != nil {
		return fmt.Errorf("timescaledb: invalid bucket width: %w", err)
	}
	if config.timezone != "" {
		if _, err := time.LoadLocation(config.timezone); err != nil {
			return fmt.Errorf("timescaledb: invalid timezone %q: %w", config.timezone, err)
		}
	}
	if config.offsetSet {
		if err := config.offset.validateOffset(); err != nil {
			return err
		}
	}
	if gapfill && (config.origin != nil || config.offsetSet) {
		return fmt.Errorf("timescaledb: time_bucket_gapfill supports timezone but not origin or offset")
	}
	if config.timezone == "" && config.origin != nil && config.offsetSet {
		return fmt.Errorf("timescaledb: origin and offset together require the timezone overload")
	}
	return nil
}

func (config bucketConfig) parameterizedSQL(timeColumn string, gapfill bool, args *[]any) (string, error) {
	if err := config.validate(gapfill); err != nil {
		return "", err
	}
	width, err := config.width.pgValue()
	if err != nil {
		return "", err
	}
	*args = append(*args, width)
	parts := []string{fmt.Sprintf("$%d::interval", len(*args)), timeColumn}
	if config.timezone != "" {
		*args = append(*args, config.timezone)
		parts = append(parts, fmt.Sprintf("timezone => $%d::text", len(*args)))
	}
	if !gapfill && config.origin != nil {
		*args = append(*args, config.origin.UTC())
		parts = append(parts, fmt.Sprintf("origin => $%d::timestamptz", len(*args)))
	}
	if !gapfill && config.offsetSet {
		offset, err := config.offset.offsetPGValue()
		if err != nil {
			return "", err
		}
		*args = append(*args, offset)
		parts = append(parts, fmt.Sprintf(`"offset" => $%d::interval`, len(*args)))
	}
	function := "time_bucket"
	if gapfill {
		function = "time_bucket_gapfill"
	}
	return function + "(" + strings.Join(parts, ", ") + ")", nil
}

func (config bucketConfig) literalSQL(timeColumn string) (string, error) {
	if err := config.validate(false); err != nil {
		return "", err
	}
	width, err := config.width.SQL()
	if err != nil {
		return "", err
	}
	parts := []string{width, timeColumn}
	if config.timezone != "" {
		parts = append(parts, "timezone => "+sqlLiteral(config.timezone))
	}
	if config.origin != nil {
		parts = append(parts, "origin => TIMESTAMPTZ "+sqlLiteral(config.origin.UTC().Format(time.RFC3339Nano)))
	}
	if config.offsetSet {
		offset, err := config.offset.offsetSQL()
		if err != nil {
			return "", err
		}
		parts = append(parts, `"offset" => `+offset)
	}
	return "time_bucket(" + strings.Join(parts, ", ") + ")", nil
}
