package extract_test

import (
	"testing"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/extract"
	"github.com/hyperspike/hagane/internal/codeboard/extract/extracttest"
	"github.com/hyperspike/hagane/internal/codeboard/extract/languages"
)

func TestNamingHelpers(t *testing.T) {
	for in, want := range map[string]string{"OrderItem": "order_item", "HTMLLayout": "html_layout", "UserID": "user_id", "Blog": "blog"} {
		if got := extract.SnakeCase(in); got != want {
			t.Errorf("SnakeCase(%q) = %q, want %q", in, got, want)
		}
	}
	for in, want := range map[string]string{"Category": "Categories", "Person": "People", "Blog": "Blogs"} {
		if got := extract.Plural(in); got != want {
			t.Errorf("Plural(%q) = %q, want %q", in, got, want)
		}
	}
}

const efContext = `using Microsoft.EntityFrameworkCore;
using Microsoft.EntityFrameworkCore.Metadata.Builders;
using System.ComponentModel.DataAnnotations.Schema;

namespace Shop;

public class Blog { public int Id { get; set; } }

[Table("posts", Schema = "blog")]
public class Post { public int Id { get; set; } }

public class Tag { public int Id { get; set; } }
public class Author { public int Id { get; set; } }
public class Comment { public int Id { get; set; } }
public class Helper { }

public class TagConfig : IEntityTypeConfiguration<Tag>
{
    public void Configure(EntityTypeBuilder<Tag> builder)
    {
        builder.ToTable("tags");
    }
}

public class ShopContext : DbContext
{
    public DbSet<Blog> Blogs { get; set; }
    public DbSet<Post> Posts { get; set; }

    protected override void OnModelCreating(ModelBuilder modelBuilder)
    {
        modelBuilder.Entity<Author>().ToTable("authors").HasKey(a => a.Id);
        modelBuilder.Entity<Comment>(b => b.ToTable("comments", "blog"));
    }
}
`

func TestEFEntitiesLinkToTables(t *testing.T) {
	root := writeTree(t, map[string]string{
		"db/001.sql": "CREATE TABLE blogs (id int);\nCREATE SCHEMA blog;\nCREATE TABLE blog.posts (id int);\n" +
			"CREATE TABLE blog.comments (id int);\nCREATE TABLE tags (id int);\n",
		"src/Shop.cs": efContext,
		"tools/q.py":  "def authors(db):\n    return db.execute(\"SELECT id FROM authors\")\n",
	})
	g := extracttest.RunAll(t, root, languages.All()...)
	ex, inf := codegraph.ProvenanceExtracted, codegraph.ProvenanceInferred
	g.WantEdges(t, map[string]string{
		"src/Shop.cs::Shop.Blog -references-> db/001.sql::public.blogs":     inf, // DbSet name, case-folded
		"src/Shop.cs::Shop.Post -references-> db/001.sql::blog.posts":       ex,  // [Table] with schema
		"src/Shop.cs::Shop.Tag -references-> db/001.sql::public.tags":       ex,  // IEntityTypeConfiguration
		"src/Shop.cs::Shop.Comment -references-> db/001.sql::blog.comments": ex,  // Entity<T>(b => b.ToTable)
		// No SQL defines authors: the entity stands in for it.
		"tools/q.py::authors -references-> src/Shop.cs::Shop.Author": inf,
	})
	g.NoEdges(t, "src/Shop.cs::Shop.Helper -references-> db/001.sql::public.blogs")
	if a := g.Nodes["src/Shop.cs::Shop.Author"].Attrs; a["table"] != "authors" || a["orm"] != "ef" {
		t.Errorf("Author attrs %v", a)
	}
	if t.Failed() {
		g.Dump(t)
	}
}

func TestEFSnapshotEF6AndSnakeCase(t *testing.T) {
	root := writeTree(t, map[string]string{
		"db/001.sql":   "CREATE TABLE snapshots (id int);\nCREATE TABLE \"People\" (id int);\nCREATE TABLE order_items (id int);\n",
		"snap/Snap.cs": "namespace Shop.Snap;\npublic class Shot { }\npublic class ShopDbSet { }\n",
		"snap/Migrations/ShopContextModelSnapshot.cs": `using Microsoft.EntityFrameworkCore;
namespace Shop.Migrations;
partial class ShopContextModelSnapshot : ModelSnapshot
{
    protected override void BuildModel(ModelBuilder modelBuilder)
    {
        modelBuilder.Entity("Shop.Snap.Shot", b =>
        {
            b.Property<int>("Id");
            b.ToTable("snapshots", (string)null);
        });
    }
}
`,
		"snap/Snap.csproj":     "<Project/>",
		"legacy/Legacy.csproj": "<Project/>",
		"snake/Snake.csproj":   "<Project/>",
		"legacy/Legacy.cs": `using System.Data.Entity;
namespace Legacy;
public class Person { }
public class LegacyContext : DbContext { public DbSet<Person> Persons { get; set; } }
`,
		"snake/Snake.cs": `using Microsoft.EntityFrameworkCore;
namespace Snake;
public class OrderItem { }
public class SnakeContext : DbContext
{
    public DbSet<OrderItem> OrderItems { get; set; }
    protected override void OnConfiguring(DbContextOptionsBuilder o) => o.UseNpgsql("").UseSnakeCaseNamingConvention();
}
`,
	})
	g := extracttest.RunAll(t, root, languages.All()...)
	ex, inf := codegraph.ProvenanceExtracted, codegraph.ProvenanceInferred
	g.WantEdges(t, map[string]string{
		"snap/Snap.cs::Shop.Snap.Shot -references-> db/001.sql::public.snapshots": ex,
		// EF 6 pluralizes the class name, not the DbSet's.
		"legacy/Legacy.cs::Legacy.Person -references-> db/001.sql::public.People":      inf,
		"snake/Snake.cs::Snake.OrderItem -references-> db/001.sql::public.order_items": inf,
	})
	if t.Failed() {
		g.Dump(t)
	}
}

func TestPythonORMModelsLinkToTables(t *testing.T) {
	root := writeTree(t, map[string]string{
		"db/001.sql": "CREATE TABLE shop_order (id int);\nCREATE TABLE shop_special (id int);\nCREATE TABLE legacy_items (id int);\n" +
			"CREATE TABLE users (id int);\nCREATE SCHEMA audit;\nCREATE TABLE audit.events (id int);\nCREATE TABLE hero (id int);\n" +
			"CREATE TABLE html_layout (id int);\nCREATE TABLE tags (id int);\n" +
			"CREATE TABLE blog_blogpage (id int);\nCREATE TABLE blog_slot (id int);\nCREATE TABLE blog_card (id int);\n",
		"shop/__init__.py": "",
		"shop/models.py": `from django.db import models

class Stamped(models.Model):
    class Meta:
        abstract = True

class Order(Stamped):
    pass

class Special(Order):
    pass

class Item(models.Model):
    class Meta:
        db_table = "legacy_items"

class OrderProxy(Order):
    class Meta:
        proxy = True
`,
		"blog/__init__.py": "",
		"blog/models.py": `from django.db import models
from wagtail.models import Orderable, Page
from wagtail.blocks import StructBlock

class BlogPage(Page):
    pass

class Slot(Orderable):
    pass

class Card(StructBlock):
    pass
`,
		"app/__init__.py": "",
		"app/db.py": `from sqlalchemy import Table, Column, MetaData
from sqlalchemy.orm import DeclarativeBase
from sqlmodel import SQLModel, Field

metadata = MetaData()

class Base(DeclarativeBase):
    pass

class User(Base):
    __tablename__ = "users"

class Event(Base):
    __tablename__ = "events"
    __table_args__ = {"schema": "audit"}

class Hero(SQLModel, table=True):
    id: int = Field(primary_key=True)

class HeroBase(SQLModel):
    name: str

tags = Table("tags", metadata, Column("id"))
`,
		"web/__init__.py": "",
		"web/models.py":   "from flask_sqlalchemy import SQLAlchemy\ndb = SQLAlchemy()\n\nclass HTMLLayout(db.Model):\n    pass\n",
		"ml/net.py":       "import tensorflow as tf\n\nclass Tags(tf.keras.Model):\n    pass\n",
	})
	g := extracttest.RunAll(t, root, languages.All()...)
	ex, inf := codegraph.ProvenanceExtracted, codegraph.ProvenanceInferred
	g.WantEdges(t, map[string]string{
		"shop/models.py::Order -references-> db/001.sql::public.shop_order":       inf, // through an abstract base
		"shop/models.py::Special -references-> db/001.sql::public.shop_special":   inf, // multi-table inheritance
		"shop/models.py::Item -references-> db/001.sql::public.legacy_items":      ex,
		"blog/models.py::BlogPage -references-> db/001.sql::public.blog_blogpage": inf,
		"blog/models.py::Slot -references-> db/001.sql::public.blog_slot":         inf,
		"app/db.py::User -references-> db/001.sql::public.users":                  ex,
		"app/db.py::Event -references-> db/001.sql::audit.events":                 ex,
		"app/db.py::Hero -references-> db/001.sql::public.hero":                   inf,
		"app/db.py::tags -references-> db/001.sql::public.tags":                   ex,
		"web/models.py::HTMLLayout -references-> db/001.sql::public.html_layout":  inf,
	})
	g.NoEdges(t,
		"shop/models.py::Stamped -references-> db/001.sql::public.shop_order",
		"shop/models.py::OrderProxy -references-> db/001.sql::public.shop_order",
		"app/db.py::HeroBase -references-> db/001.sql::public.hero",
		"blog/models.py::Card -references-> db/001.sql::public.blog_card",
		"ml/net.py::Tags -references-> db/001.sql::public.tags")
	if t.Failed() {
		g.Dump(t)
	}
}

func TestTypeScriptORMModelsLinkToTables(t *testing.T) {
	root := writeTree(t, map[string]string{
		"db/001.sql": "CREATE TABLE users (id int);\nCREATE SCHEMA billing;\nCREATE TABLE billing.invoices (id int);\n" +
			"CREATE TABLE user_profile (id int);\nCREATE TABLE accounts (id int);\nCREATE TABLE audit.logs (id int);\n",
		"src/schema.ts": `import { pgTable, pgSchema, serial } from "drizzle-orm/pg-core";
export const users = pgTable("users", { id: serial("id") });
export const billing = pgSchema("billing");
export const invoices = billing.table("invoices", { id: serial("id") });
`,
		"src/entities.ts": `import { Entity, PrimaryColumn } from "typeorm";
@Entity()
export class UserProfile { @PrimaryColumn() id!: number; }

@Entity("accounts")
export class Account { id!: number; }

@Entity({ name: "logs", schema: "audit" })
export class Log { id!: number; }

export class Plain { }
`,
	})
	g := extracttest.RunAll(t, root, languages.All()...)
	ex, inf := codegraph.ProvenanceExtracted, codegraph.ProvenanceInferred
	g.WantEdges(t, map[string]string{
		"src/schema.ts::users -references-> db/001.sql::public.users":                ex,
		"src/schema.ts::invoices -references-> db/001.sql::billing.invoices":         ex,
		"src/entities.ts::UserProfile -references-> db/001.sql::public.user_profile": inf,
		"src/entities.ts::Account -references-> db/001.sql::public.accounts":         ex,
		"src/entities.ts::Log -references-> db/001.sql::audit.logs":                  ex,
	})
	if a := g.Nodes["src/entities.ts::Account"].Attrs; a["orm"] != "typeorm" || a["table"] != "accounts" {
		t.Errorf("Account attrs %v", a)
	}
	if t.Failed() {
		g.Dump(t)
	}
}

const prismaSchema = `datasource db {
  provider = "postgresql"
  url      = env("DATABASE_URL")
}

/// A registered user.
model User {
  id      Int      @id @default(autoincrement())
  email   String   @unique // login
  role    Role     @default(USER)
  posts   Post[]
  @@map("users")
}

enum Role {
  USER
  ADMIN
}
`

func TestPrismaSchemaAndClient(t *testing.T) {
	root := writeTree(t, map[string]string{
		"prisma/migrations/0001_init/migration.sql": "CREATE TABLE \"users\" (id int);\nCREATE TABLE \"Post\" (id int);\n",
		"prisma/schema/schema.prisma":               prismaSchema,
		"prisma/schema/post.prisma":                 "model Post {\n  id Int @id\n  author User @relation(fields: [authorId], references: [id])\n  authorId Int\n}\n",
		"src/users.ts": "import { PrismaClient } from \"@prisma/client\";\nconst prisma = new PrismaClient();\n" +
			"export async function listUsers() { return prisma.user.findMany({ where: { role: \"ADMIN\" } }); }\n" +
			"export async function unrelated(x: any) { return x.cache.findMany(); }\n",
	})
	g := extracttest.RunAll(t, root, languages.All()...)
	ex, inf := codegraph.ProvenanceExtracted, codegraph.ProvenanceInferred
	g.WantNodes(t, map[string]string{
		"prisma/schema/schema.prisma::User":       "model",
		"prisma/schema/schema.prisma::User.email": "field",
		"prisma/schema/schema.prisma::Role.ADMIN": "enum_member",
	})
	g.WantEdges(t, map[string]string{
		"prisma/schema/schema.prisma::User -references-> prisma/migrations/0001_init/migration.sql::public.users": ex,
		"prisma/schema/post.prisma::Post -references-> prisma/migrations/0001_init/migration.sql::public.Post":    inf,
		"prisma/schema/schema.prisma::User.role -references-> prisma/schema/schema.prisma::Role":                  ex,
		"prisma/schema/post.prisma::Post.author -references-> prisma/schema/schema.prisma::User":                  ex,
		"src/users.ts::listUsers -references-> prisma/schema/schema.prisma::User":                                 inf,
	})
	if s := g.Nodes["prisma/schema/schema.prisma::User"].Summary; s != "A registered user." {
		t.Errorf("summary %q", s)
	}
	if s := g.Nodes["prisma/schema/schema.prisma::User.email"].Signature; s != "email String @unique" {
		t.Errorf("signature %q", s)
	}
	if t.Failed() {
		g.Dump(t)
	}
}

const gormStore = `package store

import "gorm.io/gorm"

type User struct {
	gorm.Model
	Name string
}

type OrderItem struct {
	ID  uint ` + "`gorm:\"primaryKey\"`" + `
	Qty int
}

type Profile struct{ ID uint }

func (Profile) TableName() string { return "profile_v2" }

type Category struct{ ID uint }

type Plain struct{ ID uint }

func Migrate(db *gorm.DB) error { return db.AutoMigrate(&Category{}) }
`

func TestGORMModelsLinkToTables(t *testing.T) {
	root := writeTree(t, map[string]string{
		"db/001.sql": "CREATE TABLE users (id int);\nCREATE TABLE order_items (id int);\nCREATE TABLE profile_v2 (id int);\n" +
			"CREATE TABLE categories (id int);\nCREATE TABLE plains (id int);\nCREATE TABLE t_account (id int);\n",
		"go.mod":         "module example.com/shop\n\ngo 1.24\n\nrequire gorm.io/gorm v1.30.0\n",
		"store/store.go": gormStore,
		"single/go.mod":  "module example.com/single\n\ngo 1.24\n",
		"single/single.go": "package single\n\nimport (\n\t\"gorm.io/gorm\"\n\t\"gorm.io/gorm/schema\"\n)\n\n" +
			"type Account struct {\n\tgorm.Model\n}\n\n" +
			"var cfg = &gorm.Config{NamingStrategy: schema.NamingStrategy{SingularTable: true, TablePrefix: \"t_\"}}\n",
	})
	g := extracttest.RunAll(t, root, languages.All()...)
	ex, inf := codegraph.ProvenanceExtracted, codegraph.ProvenanceInferred
	g.WantEdges(t, map[string]string{
		"store::User -references-> db/001.sql::public.users":            inf,
		"store::OrderItem -references-> db/001.sql::public.order_items": inf,
		"store::Profile -references-> db/001.sql::public.profile_v2":    ex,
		"store::Category -references-> db/001.sql::public.categories":   inf,
		"single::Account -references-> db/001.sql::public.t_account":    inf,
	})
	g.NoEdges(t, "store::Plain -references-> db/001.sql::public.plains")
	if t.Failed() {
		g.Dump(t)
	}
}

// A repository of separate examples: a model links to its own project's
// tables, or tables above it, never a sibling project's.
func TestORMTablesStayInTheirProject(t *testing.T) {
	root := writeTree(t, map[string]string{
		"db/shared.sql":                                "CREATE TABLE settings (id int);\n",
		"examples/a/e2e/fixtures/demo.sql":             "CREATE TABLE \"User\" (id int);\n",
		"examples/a/package.json":                      "{}",
		"examples/a/prisma/schema.prisma":              "model User {\n  id Int @id\n}\nmodel Setting {\n  id Int @id\n  @@map(\"settings\")\n}\n",
		"examples/a/src/q.ts":                          "export const q = 'SELECT id FROM \"User\" WHERE id = 1';\n",
		"examples/b/package.json":                      "{}",
		"examples/b/prisma/schema.prisma":              "model User {\n  id Int @id\n}\n",
		"examples/b/prisma/migrations/1/migration.sql": "CREATE TABLE \"User\" (id int);\n",
	})
	g := extracttest.RunAll(t, root, languages.All()...)
	ex, inf := codegraph.ProvenanceExtracted, codegraph.ProvenanceInferred
	g.WantEdges(t, map[string]string{
		"examples/b/prisma/schema.prisma::User -references-> examples/b/prisma/migrations/1/migration.sql::public.User": inf,
		"examples/a/prisma/schema.prisma::Setting -references-> db/shared.sql::public.settings":                         ex,
		// a's SQL reaches a's model, which stands in for its table.
		"examples/a/src/q.ts::q -references-> examples/a/prisma/schema.prisma::User": inf,
	})
	g.NoEdges(t,
		"examples/a/prisma/schema.prisma::User -references-> examples/b/prisma/migrations/1/migration.sql::public.User",
		"examples/a/src/q.ts::q -references-> examples/b/prisma/migrations/1/migration.sql::public.User",
		"examples/a/prisma/schema.prisma::User -references-> examples/a/e2e/fixtures/demo.sql::public.User")
	if t.Failed() {
		g.Dump(t)
	}
}
