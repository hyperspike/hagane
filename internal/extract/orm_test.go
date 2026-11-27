package extract_test

import (
	"testing"

	"vouchersecurity.com/codeboard/internal/codegraph"
	"vouchersecurity.com/codeboard/internal/extract"
	"vouchersecurity.com/codeboard/internal/extract/extracttest"
	"vouchersecurity.com/codeboard/internal/extract/languages"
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
			"CREATE TABLE html_layout (id int);\nCREATE TABLE tags (id int);\n",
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
		"shop/models.py::Order -references-> db/001.sql::public.shop_order":      inf, // through an abstract base
		"shop/models.py::Special -references-> db/001.sql::public.shop_special":  inf, // multi-table inheritance
		"shop/models.py::Item -references-> db/001.sql::public.legacy_items":     ex,
		"app/db.py::User -references-> db/001.sql::public.users":                 ex,
		"app/db.py::Event -references-> db/001.sql::audit.events":                ex,
		"app/db.py::Hero -references-> db/001.sql::public.hero":                  inf,
		"app/db.py::tags -references-> db/001.sql::public.tags":                  ex,
		"web/models.py::HTMLLayout -references-> db/001.sql::public.html_layout": inf,
	})
	g.NoEdges(t,
		"shop/models.py::Stamped -references-> db/001.sql::public.shop_order",
		"shop/models.py::OrderProxy -references-> db/001.sql::public.shop_order",
		"app/db.py::HeroBase -references-> db/001.sql::public.hero",
		"ml/net.py::Tags -references-> db/001.sql::public.tags")
	if t.Failed() {
		g.Dump(t)
	}
}
