package introspect

import (
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/MagnusOpera/starpac/internal/postgres/model"
)

func TestCatalogBatch(t *testing.T) {
	for _, extensions := range [][]string{nil, {"citext"}} {
		batch := catalogBatch([]string{"app"}, extensions, &model.SchemaModel{})
		if batch.Len() != 9+len(extensions) {
			t.Fatalf("unexpected query count %d", batch.Len())
		}
		for _, q := range batch.QueuedQueries {
			if q.Fn == nil || len(q.Arguments) != 1 {
				t.Fatalf("missing callback or filter for %s", q.SQL)
			}
			want := []string{"app"}
			if strings.Contains(q.SQL, "from pg_extension") {
				want = extensions
			}
			if !slices.Equal(q.Arguments[0].([]string), want) {
				t.Fatalf("wrong filter for %s", q.SQL)
			}
		}
	}
}

// Set PGPAC_TEST_DATABASE_URL to run against a disposable PostgreSQL 17+ database.
func TestLoadActualModelIntegration(t *testing.T) {
	url := os.Getenv("PGPAC_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("PGPAC_TEST_DATABASE_URL not set")
	}
	ctx := t.Context()
	conn, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	tx, err := conn.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	_, err = tx.Exec(ctx, `
 CREATE SCHEMA pgpac_catalog_test;
 SET LOCAL search_path = pgpac_catalog_test;
 CREATE TYPE status AS ENUM ('ready, active', 'isn''t ready', '');
 CREATE DOMAIN points AS integer DEFAULT 7;
 CREATE TABLE items (id integer PRIMARY KEY, label text UNIQUE, score points);
 COMMENT ON TABLE items IS 'catalog test';
 CREATE INDEX score_idx ON items(score);
 CREATE SEQUENCE item_seq;
 CREATE VIEW item_ids AS SELECT id FROM items;
 CREATE FUNCTION one() RETURNS integer LANGUAGE sql AS 'SELECT 1';
 `)
	if err != nil {
		t.Fatal(err)
	}
	m, err := LoadActualModel(ctx, conn, []string{"pgpac_catalog_test"}, []string{"plpgsql"})
	if err != nil {
		t.Fatal(err)
	}
	if len(m.Tables) != 1 || !strings.Contains(m.Tables[0].SQL, "UNIQUE") || len(m.Comments) != 1 || m.Comments[0].Comment != "catalog test" {
		t.Fatalf("tables %v comments %v", m.Tables, m.Comments)
	}
	if strings.Count(m.Tables[0].SQL, "NOT NULL") != 1 {
		t.Fatalf("expected one NOT NULL for primary key: %s", m.Tables[0].SQL)
	}
	if len(m.Indexes) != 1 || m.Indexes[0].Name != "score_idx" {
		t.Fatalf("indexes %v", m.Indexes)
	}
	if len(m.Enums) != 1 || !slices.Equal(m.Enums[0].Values, []string{"ready, active", "isn't ready", ""}) {
		t.Fatalf("enums %#v", m.Enums)
	}
	if len(m.Domains) != 1 || !strings.Contains(m.Domains[0].SQL, "DEFAULT 7") {
		t.Fatalf("domains %v", m.Domains)
	}
	if len(m.Schemas) != 1 || len(m.Views) != 1 || len(m.Routines) != 1 || len(m.Sequences) != 1 || len(m.Extensions) != 1 {
		t.Fatalf("incomplete model %#v", m)
	}
	if _, err := tx.Exec(ctx, "ALTER TABLE items ADD COLUMN note text"); err != nil {
		t.Fatal(err)
	}
}
