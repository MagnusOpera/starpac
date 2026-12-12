package diff

import (
	"fmt"
	"testing"

	"github.com/MagnusOpera/starpac/internal/d1/model"
	"github.com/MagnusOpera/starpac/internal/d1/project"
)

func BenchmarkBuildPlan(b *testing.B) {
	for _, change := range []bool{false, true} {
		b.Run(fmt.Sprintf("changed=%t", change), func(b *testing.B) {
			var desired, actual model.SchemaModel
			for i := range 200 {
				name := fmt.Sprintf("items_%d", i)
				makeTable := func(typ string) model.TableDef {
					return model.TableDef{
						Name: name,
						SQL:  fmt.Sprintf("CREATE TABLE %s (id INTEGER PRIMARY KEY, label %s)", name, typ),
						Columns: []model.ColumnDef{
							{Name: "id", Type: "INTEGER", Definition: "id INTEGER PRIMARY KEY", PrimaryKey: 1},
							{Name: "label", Position: 1, Type: typ, Definition: "label " + typ},
						},
					}
				}
				desired.Tables = append(desired.Tables, makeTable("TEXT"))
				typ := "TEXT"
				if change {
					typ = "INTEGER"
				}
				actual.Tables = append(actual.Tables, makeTable(typ))
			}
			var project projectxml.Project
			b.ReportAllocs()
			for b.Loop() {
				BuildPlan(&project, &desired, &actual, Options{})
			}
		})
	}
}
