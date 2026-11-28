# Decision: ORM models link to the tables they map

Status: accepted, 2026-11-27. Code in `internal/extract/orm.go` (linking)
and each language extractor (model detection).

## Context

SQL in string literals already references the tables it names
(`extraction-coverage.md`, "SQL in code"). Most application code does not
write SQL: it goes through an ORM, so a change to a table has no path in
the graph to the code that reads it, and `graph_impact` on a migration
finds nothing. The code already references its model classes; what is
missing is one edge, model to table.

Two shapes of repository matter:

- **A schema in SQL** (goose, Flyway, drizzle-kit, Prisma Migrate output):
  table nodes exist, and the model should reference the right one.
- **No SQL at all** (EF Core and Django keep migrations in their own
  language, SQLAlchemy often has none): there is no table node. The model
  is then the table's definition, and other uses of the table name (SQL
  strings, another ORM) should reach it.

## Decision

- **One edge.** An ORM model declaration `references` the table or view it
  maps to, from the model's node. Uses of the model already reference it,
  so impact and dependents follow without new edge kinds. The model's node
  records the mapping as attributes: `table` (and `schema` when stated)
  and `orm` (`ef`, `django`, `sqlalchemy`, ...).
- **Extractors find models, the linker finds tables.** Each extractor
  emits `Ref{Src: model, Kind: "references", Table: "schema.name"}`;
  `extract.Link` resolves every table ref before ordinary refs:
  - a table or view of that name (schema too when stated; case-sensitive
    first, then case-insensitive, as PostgreSQL folds unquoted names and
    SQL Server compares case-insensitively by default), re-created
    definitions collapsed to the lexically last file as SQL does; one
    match is an edge, two or three ambiguous;
  - only tables the model's project can see: a table whose own project
    root (the nearest directory with a manifest: `package.json`,
    `go.mod`, `*.csproj`, `pyproject.toml`, `manage.py`, ...) contains the
    model, nearest first, so a repository of separate examples does not
    link one example's model to another's migration; and none in test
    directories (`test`, `tests`, `e2e`, `fixtures`, `spec`, ...) for a
    model outside them, since a fixture database is not the model's.
    Embedded SQL follows the same two rules;
  - no match: the model stands in for the table. Embedded SQL that names a
    table no SQL defines then references the model, inferred.
- **Provenance.** A name the code states (`[Table("blogs")]`,
  `__tablename__`, `db_table`, `@Entity("users")`, `@@map`, `TableName()`
  returning a constant, an EF migration snapshot) is `extracted`; a name
  from a naming convention is `inferred`.
- **Conventions are each ORM's own**, so an inferred name is the one the
  ORM would use, not a guess at similarity:

| ORM | Model | Explicit name | Default name |
| --- | --- | --- | --- |
| EF Core | entity of a `DbSet<T>` property, `Entity<T>()`, `IEntityTypeConfiguration<T>`, or `[Table]` | `[Table("n", Schema = "s")]`, `ToTable("n", "s")` (fluent or `EntityTypeBuilder<T>` in `Configure`), migration snapshot `Entity("Ns.T", b => b.ToTable("n"))` | the `DbSet` property's name, else the class name; snake_case with `UseSnakeCaseNamingConvention()` |
| EF 6 (`System.Data.Entity`) | as EF Core | `[Table]`, `ToTable` | the class name, pluralized |
| Django | subclass of `models.Model`, of another model, or of a class imported from a `*.models` module (Wagtail's `Page` and `Orderable`, `ClusterableModel`, `TaggedItemBase`), not `abstract` | `Meta.db_table` | `<app label>_<model name lower-cased>`, the app label being the app's directory name |
| SQLAlchemy, SQLModel | declarative class with `__tablename__`, `Table("n", metadata)`, SQLModel `table=True` | `__tablename__`, `Table("n", ..., schema=)` | SQLModel: class name lower-cased; Flask-SQLAlchemy 3 (`db.Model`): CamelCase to snake_case |
| Drizzle | `pgTable`, `mysqlTable`, `sqliteTable`, `pgSchema(s).table` | the first argument | none |
| TypeORM | `@Entity` class | `@Entity("n")`, `@Entity({ name, schema })` | class name snake_cased (`DefaultNamingStrategy`) |
| Prisma | `model` in `schema.prisma` | `@@map("n")`, `@@schema("s")` | the model name |
| GORM | struct embedding `gorm.Model`, passed to `AutoMigrate`, `Model(&T{})` or `Table` helpers, or with `gorm:` tags | `TableName()` returning a constant | snake_case, pluralized as `jinzhu/inflection` does |
| xorm | in a Go module importing xorm: `new(T)`, `&T{}` or `T{}` passed to `Sync`, `Sync2`, `CreateTables`, `CreateTable` or a `RegisterModel` helper (Gitea's and Forgejo's `models/db`), or a struct with an `xorm:"pk"` or `"autoincr"` tag | `TableName()` returning a constant | the module's mapper (`SetMapper`, `SetTableMapper`): `SnakeMapper` by default (`_` before every capital: `UserID` is `user_i_d`), `GonicMapper` (initialisms kept: `user_id`), `SameMapper`, inside `NewPrefixMapper` or `NewSuffixMapper`; never pluralized |

- **Prisma gets an extractor.** `schema.prisma` is a schema language:
  models, fields, enums and relations become nodes (`prisma/schema.prisma
  ::User`, fields `::User.email`), relations reference their target models,
  and the generated client's accessors (`prisma.user.findMany`) reference
  the model, inferred.
- **EF's migration snapshot is authoritative.** `*ModelSnapshot.cs` states
  each entity's full name and table; when present it overrides the
  conventions, extracted.
- **Not modelled:** columns (a model's fields to a table's columns),
  runtime table names (`TableName()` computing its result, Django's
  `db_table` from settings), naming strategies other than the ones above,
  inheritance mappings beyond "a subclass of a model is a model" (TPH, TPT,
  single-table), and Ruby (no extractor). Java's JPA and Hibernate
  (`@Entity`, `@Table`) fit the same shape and come next.

## Measured

Seven public projects, every model checked against the project's own
declarations:

| Project | ORM | Models found | Tables right | Notes |
| --- | --- | --- | --- | --- |
| eShopOnWeb | EF Core | 8 of 8 | 8 | `Catalog` from an `IEntityTypeConfiguration`, `AspNetUsers` from the Identity snapshot |
| bakerydemo | Django, Wagtail | 29 of 29 | 29 | 6 before `*.models` bases counted |
| golang-gin-realworld-example-app | GORM v1 | 7 of 7 | 7 | |
| full-stack-fastapi-template | SQLModel | 2 of 2 | 2 | |
| redash | Flask-SQLAlchemy | 19 of 19 | 19 | `Event` matched a demo data source's `events` fixture until test directories were excluded |
| prisma-examples | Prisma, Drizzle, TypeORM | 151 | 18 linked, all within their own example | 126 links before project scoping, most to other examples' migrations |
| forgejo | xorm (`GonicMapper`) | 132 outside migrations (plus 61 migration copies); all 127 registered beans | 131 | every one of the 70 `models/fixtures/*.yml` tables named by a model; `Organization` and `shortRelease` map `user` and `release` through `TableName()`; `db.ResourceIndex`, a keyed template for tables named at the call (`issue_index`), stands in for a `resource_index` that does not exist |

None of these keep their schema in SQL beside the models except Prisma's
migrations, so most models stand in for their tables. Extraction of
prisma-examples (177 MB) takes 0.75 s.

## Consequences

- A table's dependents include the models that map it and, through them,
  the code that uses the models; `graph_impact` on a migration reaches
  application code in ORM projects.
- In a repository without SQL, models become the schema: embedded SQL and
  documents' mentions resolve to them.
- An inferred convention can be wrong when a project configures a naming
  strategy we do not read. The edge is then missing (no table of that
  name) rather than wrong, unless another table happens to have that name.
- Extraction cost is a pass over declarations each extractor already
  visits; the linker's table pass is one map lookup per model.
