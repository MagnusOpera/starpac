package introspect

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"testing"

	_ "modernc.org/sqlite"
)

type fixtureQueryer struct{}

func (fixtureQueryer) Query(_ context.Context, sql string) ([]map[string]any, error) {
	switch {
	case strings.Contains(sql, "FROM sqlite_schema"):
		return []map[string]any{
			{"type": "table", "name": "widgets", "tbl_name": "widgets", "sql": "CREATE TABLE widgets (id INTEGER PRIMARY KEY, parent_id INTEGER REFERENCES widgets(id))"},
			{"type": "table", "name": "d1_migrations", "tbl_name": "d1_migrations", "sql": "CREATE TABLE d1_migrations(id INTEGER)"},
			{"type": "index", "name": "idx_widgets_parent", "tbl_name": "widgets", "sql": "CREATE INDEX idx_widgets_parent ON widgets(parent_id)"},
			{"type": "view", "name": "widget_ids", "tbl_name": "widget_ids", "sql": "CREATE VIEW widget_ids AS SELECT id FROM widgets"},
			{"type": "trigger", "name": "widgets_changed", "tbl_name": "widgets", "sql": "CREATE TRIGGER widgets_changed AFTER UPDATE ON widgets BEGIN SELECT 1; END"},
		}, nil
	case strings.Contains(sql, "table_xinfo"):
		return []map[string]any{
			{"cid": float64(0), "name": "id", "type": "INTEGER", "notnull": float64(0), "dflt_value": nil, "pk": float64(1), "hidden": float64(0)},
			{"cid": float64(1), "name": "parent_id", "type": "INTEGER", "notnull": float64(0), "dflt_value": nil, "pk": float64(0), "hidden": float64(0)},
		}, nil
	case strings.Contains(sql, "foreign_key_list"):
		return []map[string]any{{
			"id": float64(0), "seq": float64(0), "table": "widgets", "from": "parent_id", "to": "id",
			"on_update": "NO ACTION", "on_delete": "NO ACTION", "match": "NONE",
		}}, nil
	default:
		return nil, fmt.Errorf("unexpected query %q", sql)
	}
}

func TestLoadRemoteBuildsSemanticSchema(t *testing.T) {
	schema, err := LoadRemote(context.Background(), fixtureQueryer{}, func(objectType, name string) bool {
		return objectType == "table" && name == "d1_migrations"
	})
	if err != nil {
		t.Fatalf("LoadRemote returned error: %v", err)
	}
	if schema.SQLiteVersion != "" {
		t.Fatalf("SQLiteVersion = %q", schema.SQLiteVersion)
	}
	if len(schema.Tables) != 1 || len(schema.Tables[0].Columns) != 2 || len(schema.Tables[0].ForeignKeys) != 1 {
		t.Fatalf("unexpected table model: %#v", schema.Tables)
	}
	if len(schema.Indexes) != 1 || len(schema.Views) != 1 || len(schema.Triggers) != 1 {
		t.Fatalf("unexpected secondary objects: %#v", schema)
	}
	if schema.Tables[0].Columns[1].Definition != "parent_id INTEGER REFERENCES widgets(id)" {
		t.Fatalf("unexpected column definition: %q", schema.Tables[0].Columns[1].Definition)
	}
}

func (q fixtureQueryer) QueryBatch(ctx context.Context, statements []string) ([][]map[string]any, error) {
	var results [][]map[string]any
	for _, statement := range statements {
		rows, err := q.Query(ctx, statement)
		if err != nil {
			return nil, err
		}
		results = append(results, rows)
	}
	return results, nil
}

type batchFixture struct {
	batches  int
	truncate bool
}

func (*batchFixture) Query(context.Context, string) ([]map[string]any, error) {
	var rows []map[string]any
	for i := range 17 {
		rows = append(rows, map[string]any{"type": "table", "name": fmt.Sprintf("t%02d", i), "sql": "CREATE TABLE t(id INTEGER)"})
	}
	return rows, nil
}

func (q *batchFixture) QueryBatch(_ context.Context, statements []string) ([][]map[string]any, error) {
	var results [][]map[string]any
	for i := 0; i < len(statements); i += 2 {
		name := fmt.Sprintf("t%02d", 16*q.batches+i/2)
		if statements[i] != `PRAGMA table_xinfo("`+name+`")` || statements[i+1] != `PRAGMA foreign_key_list("`+name+`")` {
			return nil, fmt.Errorf("unexpected queries %v", statements)
		}
		results = append(results, []map[string]any{{"name": name}}, nil)
	}
	q.batches++
	if q.truncate {
		results = results[:len(results)-1]
	}
	return results, nil
}

func TestRemoteBatchBoundaries(t *testing.T) {
	q := &batchFixture{}
	m, err := LoadRemote(t.Context(), q, nil)
	if err != nil {
		t.Fatal(err)
	}
	if q.batches != 2 || len(m.Tables) != 17 {
		t.Fatalf("got %d batches for %d tables", q.batches, len(m.Tables))
	}
	for _, table := range m.Tables {
		if len(table.Columns) != 1 || table.Columns[0].Name != table.Name || len(table.ForeignKeys) != 0 {
			t.Fatalf("misassigned results: %#v", table)
		}
	}
	if _, err := LoadRemote(t.Context(), &batchFixture{truncate: true}, nil); err == nil {
		t.Fatal("accepted incomplete batch")
	}
}

func TestLocalImplicitForeignKeyTarget(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec("CREATE TABLE parent(id INTEGER PRIMARY KEY); CREATE TABLE child(pid INTEGER REFERENCES parent)"); err != nil {
		t.Fatal(err)
	}
	m, err := LoadLocal(t.Context(), db, nil)
	if err != nil {
		t.Fatal(err)
	}
	keys := m.Tables[0].ForeignKeys
	if len(keys) != 1 || keys[0].Table != "parent" || keys[0].To != "" {
		t.Fatalf("unexpected keys %#v", keys)
	}
}
