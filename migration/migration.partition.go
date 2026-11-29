package migration

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/0x626f/pgxext/repository"
)

// Place overrides entity's schema for migrations. Its columns, constraints,
// indexes and partitioning still come from the wrapped entity.
func Place(entity repository.IEntity, schema string) repository.IEntity {
	return placedEntity{IEntity: entity, schema: schema}
}

type placedEntity struct {
	repository.IEntity
	schema string
}

func (entity placedEntity) Schema() string { return entity.schema }

func (model tableModel) validatePartitioning() error {
	partition := model.partition
	if partition.Method == "" {
		if len(partition.Keys) > 0 || partition.Partitions != 0 {
			return fmt.Errorf("%w: partition keys need a method", ErrInvalidEntity)
		}
		return nil
	}
	if !slices.Contains([]PartitionMethod{Hash, Range, List}, partition.Method) || len(partition.Keys) == 0 {
		return fmt.Errorf("%w: invalid partition method or keys", ErrInvalidEntity)
	}
	for _, key := range partition.Keys {
		if !slices.ContainsFunc(model.columns, func(column columnModel) bool { return column.name == key }) {
			return fmt.Errorf("%w: unknown partition key %q", ErrInvalidEntity, key)
		}
	}
	if partition.Method == Hash && partition.Partitions < 1 || partition.Method != Hash && partition.Partitions != 0 {
		return fmt.Errorf("%w: invalid partition count", ErrInvalidEntity)
	}
	return nil
}

func (model tableModel) partitionSQL(names namer) string {
	if model.partition.Method == "" {
		return ""
	}
	return " PARTITION BY " + strings.ToUpper(string(model.partition.Method)) + " (" + names.list(model.partition.Keys) + ")"
}

func (sync *synchronizer) checkPartitioning(ctx context.Context, model tableModel) error {
	var method string
	var keys []string
	err := sync.tx.QueryRow(ctx, `SELECT COALESCE(p.partstrat::text, ''),
	ARRAY(SELECT a.attname::text FROM unnest(p.partattrs) WITH ORDINALITY AS k(num, pos)
	JOIN pg_attribute a ON a.attrelid = c.oid AND a.attnum = k.num ORDER BY k.pos)
	FROM pg_class c LEFT JOIN pg_partitioned_table p ON p.partrelid = c.oid
	WHERE c.oid = $1::regclass`, model.sqlName(sync.names)).Scan(&method, &keys)
	if err != nil {
		return err
	}
	wanted := map[PartitionMethod]string{Hash: "h", Range: "r", List: "l"}[model.partition.Method]
	if method != wanted || !slices.Equal(keys, model.partition.Keys) {
		return fmt.Errorf("%w: %s", ErrPartitionChange, model.name())
	}
	if model.partition.Method == Hash {
		var bounds []string
		rows, err := sync.tx.Query(ctx, `SELECT pg_get_expr(c.relpartbound, c.oid) FROM pg_inherits i JOIN pg_class c ON c.oid = i.inhrelid WHERE i.inhparent = $1::regclass`, model.sqlName(sync.names))
		if err != nil {
			return err
		}
		for rows.Next() {
			var bound string
			if err := rows.Scan(&bound); err != nil {
				rows.Close()
				return err
			}
			bounds = append(bounds, bound)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		for _, bound := range bounds {
			if !strings.HasPrefix(bound, fmt.Sprintf("FOR VALUES WITH (modulus %d,", model.partition.Partitions)) {
				return fmt.Errorf("%w: %s partition count", ErrPartitionChange, model.name())
			}
		}
	}
	return nil
}

func (sync *synchronizer) partitions(ctx context.Context, model tableModel) error {
	if model.partition.Method != Hash {
		return nil
	}
	for partition := range model.partition.Partitions {
		name := sync.names.qualified(model.schema, derivedName(fmt.Sprintf("%s_p%02d", model.table, partition)))
		exists, err := tableExists(ctx, sync.tx, name)
		if err != nil {
			return err
		}
		if !exists {
			statement := fmt.Sprintf("CREATE TABLE %s PARTITION OF %s FOR VALUES WITH (MODULUS %d, REMAINDER %d)", name, model.sqlName(sync.names), model.partition.Partitions, partition)
			if err := sync.apply(ctx, statement); err != nil {
				return err
			}
		}
	}
	return nil
}
