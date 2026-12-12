package introspect

import (
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/MagnusOpera/starpac/internal/postgres/model"
)

func LoadActualModel(ctx context.Context, conn *pgx.Conn, ownedSchemas, managedExtensions []string) (*model.SchemaModel, error) {
	var versionNum int
	if err := conn.QueryRow(ctx, `select current_setting('server_version_num')::int`).Scan(&versionNum); err != nil {
		return nil, err
	}
	targetVersion := versionNum / 10000
	if targetVersion < 17 {
		return nil, fmt.Errorf("target database is PostgreSQL %d, but pgpac requires PostgreSQL 17 or newer", targetVersion)
	}

	m := &model.SchemaModel{PostgresVersion: targetVersion}
	batch := catalogBatch(ownedSchemas, managedExtensions, m)
	if err := conn.SendBatch(ctx, batch).Close(); err != nil {
		return nil, err
	}
	model.Sort(m)
	return m, nil
}

func catalogBatch(ownedSchemas, managedExtensions []string, m *model.SchemaModel) *pgx.Batch {
	batch := &pgx.Batch{}
	queueSchemas(batch, ownedSchemas, m)
	queueExtensions(batch, managedExtensions, m)
	queueTables(batch, ownedSchemas, m)
	queueIndexes(batch, ownedSchemas, m)
	queueViews(batch, ownedSchemas, m)
	queueRoutines(batch, ownedSchemas, m)
	queueEnums(batch, ownedSchemas, m)
	queueDomains(batch, ownedSchemas, m)
	queueSequences(batch, ownedSchemas, m)
	return batch
}

func queueSchemas(batch *pgx.Batch, ownedSchemas []string, m *model.SchemaModel) {
	batch.Queue(`select nspname from pg_namespace where nspname = any($1::text[])`, ownedSchemas).Query(func(rows pgx.Rows) error {
		for rows.Next() {
			var schema string
			if err := rows.Scan(&schema); err != nil {
				return err
			}
			m.Schemas = append(m.Schemas, model.SchemaDef{Name: schema, SQL: model.CanonicalSQL(fmt.Sprintf("CREATE SCHEMA %s", quoteIdent(schema)))})
		}
		return rows.Err()
	})
}

func queueExtensions(batch *pgx.Batch, managedExtensions []string, m *model.SchemaModel) {
	if len(managedExtensions) == 0 {
		return
	}

	batch.Queue(`select extname, extversion from pg_extension where extname = any($1::text[])`, managedExtensions).Query(func(rows pgx.Rows) error {
		for rows.Next() {
			var name, version string
			if err := rows.Scan(&name, &version); err != nil {
				return err
			}
			m.Extensions = append(m.Extensions, model.ExtensionDef{
				Name:    name,
				Version: version,
				SQL:     model.CanonicalSQL(fmt.Sprintf("CREATE EXTENSION %s VERSION '%s'", quoteIdent(name), version)),
			})
		}
		return rows.Err()
	})
}

func queueTables(batch *pgx.Batch, ownedSchemas []string, m *model.SchemaModel) {
	type column struct {
		name       string
		dataType   string
		notNull    bool
		defaultSQL string
		comment    string
	}
	type tableAgg struct {
		schema  string
		name    string
		comment string
		cols    []column
	}
	tables := map[string]*tableAgg{}
	batch.Queue(`
select
  n.nspname,
  c.relname,
  obj_description(c.oid, 'pg_class'),
  a.attname,
  format_type(a.atttypid, a.atttypmod),
  a.attnotnull,
  pg_get_expr(ad.adbin, ad.adrelid),
  col_description(c.oid, a.attnum)
from pg_class c
join pg_namespace n on n.oid = c.relnamespace
join pg_attribute a on a.attrelid = c.oid
left join pg_attrdef ad on ad.adrelid = a.attrelid and ad.adnum = a.attnum
where c.relkind in ('r','p')
  and a.attnum > 0
  and not a.attisdropped
  and n.nspname = any($1::text[])
order by n.nspname, c.relname, a.attnum`, ownedSchemas).Query(func(rows pgx.Rows) error {
		for rows.Next() {
			var schema, name string
			var tableComment *string
			var colName, dataType string
			var notNull bool
			var defaultSQL *string
			var colComment *string
			if err := rows.Scan(&schema, &name, &tableComment, &colName, &dataType, &notNull, &defaultSQL, &colComment); err != nil {
				return err
			}
			key := model.QualifiedName(schema, name)
			agg, ok := tables[key]
			if !ok {
				agg = &tableAgg{schema: schema, name: name}
				if tableComment != nil {
					agg.comment = *tableComment
				}
				tables[key] = agg
			}
			agg.cols = append(agg.cols, column{
				name:       colName,
				dataType:   dataType,
				notNull:    notNull,
				defaultSQL: deref(defaultSQL),
				comment:    deref(colComment),
			})
		}
		return rows.Err()
	})

	batch.Queue(`
select
  n.nspname,
  c.relname,
  co.conname,
  pg_get_constraintdef(co.oid, true)
from pg_constraint co
join pg_class c on c.oid = co.conrelid
join pg_namespace n on n.oid = c.relnamespace
where n.nspname = any($1::text[])
  -- PostgreSQL 18 also lists NOT NULL here. attnotnull already supplies it.
  and co.contype <> 'n'
order by n.nspname, c.relname, co.conname`, ownedSchemas).Query(func(constraintRows pgx.Rows) error {
		constraints := map[string][]string{}
		for constraintRows.Next() {
			var schema, name, constraintName, definition string
			if err := constraintRows.Scan(&schema, &name, &constraintName, &definition); err != nil {
				return err
			}
			key := model.QualifiedName(schema, name)
			constraints[key] = append(constraints[key], fmt.Sprintf("CONSTRAINT %s %s", quoteIdent(constraintName), definition))
		}
		if constraintRows.Err() != nil {
			return constraintRows.Err()
		}

		for key, table := range tables {
			var parts []string
			for _, col := range table.cols {
				line := fmt.Sprintf("%s %s", quoteIdent(col.name), col.dataType)
				if col.defaultSQL != "" {
					line += " DEFAULT " + col.defaultSQL
				}
				if col.notNull {
					line += " NOT NULL"
				}
				parts = append(parts, line)
			}
			parts = append(parts, constraints[key]...)
			sql := fmt.Sprintf("CREATE TABLE %s (%s)", model.QualifiedName(quoteIdent(table.schema), quoteIdent(table.name)), strings.Join(parts, ", "))
			m.Tables = append(m.Tables, model.TableDef{Schema: table.schema, Name: table.name, SQL: model.CanonicalSQL(sql)})
			if table.comment != "" {
				m.Comments = append(m.Comments, model.CommentDef{
					ObjectType: "table",
					ObjectKey:  key,
					Comment:    table.comment,
					SQL:        model.CanonicalSQL(fmt.Sprintf("COMMENT ON TABLE %s IS '%s'", key, escapeLiteral(table.comment))),
				})
			}
			for _, col := range table.cols {
				if col.comment == "" {
					continue
				}
				objectKey := key + "." + col.name
				m.Comments = append(m.Comments, model.CommentDef{
					ObjectType: "column",
					ObjectKey:  objectKey,
					Comment:    col.comment,
					SQL:        model.CanonicalSQL(fmt.Sprintf("COMMENT ON COLUMN %s.%s IS '%s'", key, quoteIdent(col.name), escapeLiteral(col.comment))),
				})
			}
		}
		return nil
	})
}

func queueIndexes(batch *pgx.Batch, ownedSchemas []string, m *model.SchemaModel) {
	batch.Queue(`
select
  ni.nspname,
  i.relname,
  nt.nspname,
  t.relname,
  pg_get_indexdef(i.oid)
from pg_index x
join pg_class i on i.oid = x.indexrelid
join pg_class t on t.oid = x.indrelid
join pg_namespace ni on ni.oid = i.relnamespace
join pg_namespace nt on nt.oid = t.relnamespace
where nt.nspname = any($1::text[])
  and not x.indisprimary
  and not exists (
    select 1 from pg_constraint co
    where co.conindid = i.oid and co.contype in ('u', 'x')
  )
order by ni.nspname, i.relname`, ownedSchemas).Query(func(rows pgx.Rows) error {
		for rows.Next() {
			var schema, name, tableSchema, tableName, sql string
			if err := rows.Scan(&schema, &name, &tableSchema, &tableName, &sql); err != nil {
				return err
			}
			m.Indexes = append(m.Indexes, model.IndexDef{
				Schema:      schema,
				Name:        name,
				TableSchema: tableSchema,
				TableName:   tableName,
				SQL:         model.CanonicalSQL(sql),
			})
		}
		return rows.Err()
	})
}

func queueViews(batch *pgx.Batch, ownedSchemas []string, m *model.SchemaModel) {
	batch.Queue(`
select
  n.nspname,
  c.relname,
  pg_get_viewdef(c.oid, true)
from pg_class c
join pg_namespace n on n.oid = c.relnamespace
where c.relkind = 'v'
  and n.nspname = any($1::text[])
order by n.nspname, c.relname`, ownedSchemas).Query(func(rows pgx.Rows) error {
		for rows.Next() {
			var schema, name, definition string
			if err := rows.Scan(&schema, &name, &definition); err != nil {
				return err
			}
			sql := fmt.Sprintf("CREATE VIEW %s AS %s", model.QualifiedName(quoteIdent(schema), quoteIdent(name)), definition)
			m.Views = append(m.Views, model.ViewDef{Schema: schema, Name: name, SQL: model.CanonicalSQL(sql)})
		}
		return rows.Err()
	})
}

func queueRoutines(batch *pgx.Batch, ownedSchemas []string, m *model.SchemaModel) {
	batch.Queue(`
select
  n.nspname,
  p.proname,
  pg_get_function_identity_arguments(p.oid),
  case p.prokind when 'p' then 'procedure' else 'function' end,
  pg_get_functiondef(p.oid)
from pg_proc p
join pg_namespace n on n.oid = p.pronamespace
where n.nspname = any($1::text[])
order by n.nspname, p.proname, pg_get_function_identity_arguments(p.oid)`, ownedSchemas).Query(func(rows pgx.Rows) error {
		for rows.Next() {
			var schema, name, identityArgs, kind, sql string
			if err := rows.Scan(&schema, &name, &identityArgs, &kind, &sql); err != nil {
				return err
			}
			m.Routines = append(m.Routines, model.RoutineDef{
				Schema:       schema,
				Name:         name,
				IdentityArgs: identityArgs,
				Kind:         kind,
				SQL:          model.CanonicalSQL(sql),
			})
		}
		return rows.Err()
	})
}

func queueEnums(batch *pgx.Batch, ownedSchemas []string, m *model.SchemaModel) {
	batch.Queue(`
select
  n.nspname,
  t.typname,
  array_agg(e.enumlabel::text order by e.enumsortorder),
  string_agg(quote_literal(e.enumlabel), ', ' order by e.enumsortorder)
from pg_type t
join pg_namespace n on n.oid = t.typnamespace
join pg_enum e on e.enumtypid = t.oid
where n.nspname = any($1::text[])
group by n.nspname, t.typname
order by n.nspname, t.typname`, ownedSchemas).Query(func(rows pgx.Rows) error {
		for rows.Next() {
			var schema, name, labels string
			var values []string
			if err := rows.Scan(&schema, &name, &values, &labels); err != nil {
				return err
			}
			sql := fmt.Sprintf("CREATE TYPE %s AS ENUM (%s)", model.QualifiedName(quoteIdent(schema), quoteIdent(name)), labels)
			m.Enums = append(m.Enums, model.EnumDef{
				Schema: schema,
				Name:   name,
				Values: values,
				SQL:    model.CanonicalSQL(sql),
			})
		}
		return rows.Err()
	})
}

func queueDomains(batch *pgx.Batch, ownedSchemas []string, m *model.SchemaModel) {
	batch.Queue(`
select
  n.nspname,
  t.typname,
  format_type(t.typbasetype, t.typtypmod),
  t.typnotnull,
  pg_get_expr(t.typdefaultbin, 0),
  (
    select string_agg(pg_get_constraintdef(c.oid, true), ' ')
    from pg_constraint c
    where c.contypid = t.oid
  )
from pg_type t
join pg_namespace n on n.oid = t.typnamespace
where t.typtype = 'd'
  and n.nspname = any($1::text[])
order by n.nspname, t.typname`, ownedSchemas).Query(func(rows pgx.Rows) error {
		for rows.Next() {
			var schema, name, baseType string
			var notNull bool
			var defaultSQL, constraints *string
			if err := rows.Scan(&schema, &name, &baseType, &notNull, &defaultSQL, &constraints); err != nil {
				return err
			}
			parts := []string{fmt.Sprintf("CREATE DOMAIN %s AS %s", model.QualifiedName(quoteIdent(schema), quoteIdent(name)), baseType)}
			if defaultSQL != nil && *defaultSQL != "" {
				parts = append(parts, "DEFAULT "+*defaultSQL)
			}
			if notNull {
				parts = append(parts, "NOT NULL")
			}
			if constraints != nil && *constraints != "" {
				parts = append(parts, *constraints)
			}
			m.Domains = append(m.Domains, model.DomainDef{Schema: schema, Name: name, SQL: model.CanonicalSQL(strings.Join(parts, " "))})
		}
		return rows.Err()
	})
}

func queueSequences(batch *pgx.Batch, ownedSchemas []string, m *model.SchemaModel) {
	batch.Queue(`
select
  schemaname,
  sequencename,
  data_type,
  start_value,
  increment_by,
  min_value,
  max_value,
  cycle,
  cache_size
from pg_sequences
where schemaname = any($1::text[])
order by schemaname, sequencename`, ownedSchemas).Query(func(rows pgx.Rows) error {
		for rows.Next() {
			var schema, name, dataType string
			var startValue, incrementBy, minValue, maxValue, cacheSize int64
			var cycle bool
			if err := rows.Scan(&schema, &name, &dataType, &startValue, &incrementBy, &minValue, &maxValue, &cycle, &cacheSize); err != nil {
				return err
			}
			sql := fmt.Sprintf(
				"CREATE SEQUENCE %s AS %s INCREMENT BY %d MINVALUE %d MAXVALUE %d START WITH %d CACHE %d %s",
				model.QualifiedName(quoteIdent(schema), quoteIdent(name)),
				dataType,
				incrementBy,
				minValue,
				maxValue,
				startValue,
				cacheSize,
				map[bool]string{true: "CYCLE", false: "NO CYCLE"}[cycle],
			)
			m.Sequences = append(m.Sequences, model.SequenceDef{Schema: schema, Name: name, SQL: model.CanonicalSQL(sql)})
		}
		return rows.Err()
	})
}

func quoteIdent(s string) string {
	return `"` + strings.ReplaceAll(s, `"`, `""`) + `"`
}

func escapeLiteral(s string) string {
	return strings.ReplaceAll(s, `'`, `''`)
}

func deref(ptr *string) string {
	if ptr == nil {
		return ""
	}
	return *ptr
}
