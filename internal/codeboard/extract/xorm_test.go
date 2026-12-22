package extract_test

import (
	"testing"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/extract/extracttest"
	"github.com/hyperspike/hagane/internal/codeboard/extract/languages"
)

// Gitea and Forgejo's layout: models/db wraps xorm and sets GonicMapper;
// model files import only models/db, registering beans with RegisterModel.
const xormEngine = `package db

import (
	"xorm.io/xorm"
	"xorm.io/xorm/names"
)

var x *xorm.Engine

func RegisterModel(bean any) {}

func Init() { x.SetMapper(names.GonicMapper{}) }
`

const xormModels = `package models

import "example.com/forge/db"

type User struct {
	ID   int64 ` + "`xorm:\"pk autoincr\"`" + `
	Name string
}

type HTMLPage struct {
	ID int64 ` + "`xorm:\"pk\"`" + `
}

// Registered, with no key tag.
type LFSLock struct{ Path string }

// TableName names it: an xorm model, not a GORM one.
type Repo struct{ Name string }

func (Repo) TableName() string { return "repository" }

// Query results and embedded parts carry other xorm tags.
type Stats struct {
	Count int ` + "`xorm:\"'count'\"`" + `
}

type Plain struct{ ID int64 }

func init() {
	db.RegisterModel(new(LFSLock))
	db.RegisterModel(&Repo{})
}
`

func TestXormModelsLinkToTables(t *testing.T) {
	root := writeTree(t, map[string]string{
		"go.mod":           "module example.com/forge\n\ngo 1.24\n\nrequire xorm.io/xorm v1.3.11\n",
		"db/engine.go":     xormEngine,
		"models/models.go": xormModels,
		"models/schema.sql": "CREATE TABLE \"user\" (id int);\nCREATE TABLE html_page (id int);\nCREATE TABLE lfs_lock (id int);\n" +
			"CREATE TABLE repository (id int);\nCREATE TABLE stats (id int);\nCREATE TABLE plain (id int);\n",
		// The default SnakeMapper, a prefix mapper, and Sync2.
		"legacy/go.mod": "module example.com/legacy\n\ngo 1.24\n",
		"legacy/store.go": "package legacy\n\nimport (\n\t\"xorm.io/xorm\"\n\t\"xorm.io/xorm/names\"\n)\n\n" +
			"type APIKey struct{ Key string }\n\n" +
			"func Setup(x *xorm.Engine) error {\n" +
			"\tx.SetTableMapper(names.NewPrefixMapper(names.SnakeMapper{}, \"t_\"))\n" +
			"\treturn x.Sync2(new(APIKey))\n}\n",
		"legacy/schema.sql": "CREATE TABLE t_a_p_i_key (id int);\n",
	})
	g := extracttest.RunAll(t, root, languages.All()...)
	ex, inf := codegraph.ProvenanceExtracted, codegraph.ProvenanceInferred
	g.WantEdges(t, map[string]string{
		"models::User -references-> models/schema.sql::public.user":          inf,
		"models::HTMLPage -references-> models/schema.sql::public.html_page": inf,
		"models::LFSLock -references-> models/schema.sql::public.lfs_lock":   inf,
		"models::Repo -references-> models/schema.sql::public.repository":    ex,
		"legacy::APIKey -references-> legacy/schema.sql::public.t_a_p_i_key": inf,
	})
	g.NoEdges(t,
		"models::Stats -references-> models/schema.sql::public.stats",
		"models::Plain -references-> models/schema.sql::public.plain",
	)
	for key, table := range map[string]string{"models::User": "user", "models::Repo": "repository", "legacy::APIKey": "t_a_p_i_key"} {
		n := g.Nodes[key]
		if n.Attrs["orm"] != "xorm" || n.Attrs["table"] != table {
			t.Errorf("%s attrs %v, want orm xorm, table %s", key, n.Attrs, table)
		}
	}
	if t.Failed() {
		g.Dump(t)
	}
}
