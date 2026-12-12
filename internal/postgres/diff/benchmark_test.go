package diff

import (
	"fmt"
	"testing"

	"github.com/MagnusOpera/starpac/internal/postgres/model"
	"github.com/MagnusOpera/starpac/internal/postgres/project"
)

func BenchmarkBuildPlan(b *testing.B) {
	for _, scenario := range []string{"identical", "quoted", "changed"} {
		b.Run(scenario, func(b *testing.B) {
			var desired, actual model.SchemaModel
			for i := range 200 {
				name := fmt.Sprintf("items_%d", i)
				makeTable := func(typ string) model.TableDef {
					return model.TableDef{
						Name:   name,
						SQL:    fmt.Sprintf("CREATE TABLE %s (id INTEGER PRIMARY KEY, label %s)", name, typ),
						Schema: "public",
					}
				}
				desired.Tables = append(desired.Tables, makeTable("TEXT"))
				typ := "TEXT"
				if scenario == "changed" {
					typ = "INTEGER"
				}
				live := makeTable(typ)
				if scenario != "identical" {
					live.SQL = fmt.Sprintf(`CREATE TABLE "public"."%s" ("id" integer NOT NULL, "label" %s, CONSTRAINT "%s_pkey" PRIMARY KEY (id))`, name, typ, name)
				}
				actual.Tables = append(actual.Tables, live)
			}
			var project projectxml.Project
			b.ReportAllocs()
			for b.Loop() {
				BuildPlan(&project, &desired, &actual, Options{})
			}
		})
	}
}
