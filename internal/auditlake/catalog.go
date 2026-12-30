package auditlake

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"regexp"
	"strconv"
	"strings"

	"github.com/apache/iceberg-go"
	icebergio "github.com/apache/iceberg-go/io"
	"github.com/apache/iceberg-go/table"
)

// catalog is iceberg-go's CatalogIO over Hagane's database, for one table:
// its pointer moves by compare-and-set (commit), in audit_lakes for
// audit_events and in audit_lake_tables for the others. A commit is
// forwarded to the customer's catalog, if the export has one and it was
// at the commit's old pointer.
type catalog struct {
	name  string // the table's name
	loc   string // its location
	fio   icebergio.IO
	props iceberg.Properties // the new table's

	// commit moves the pointer from old to new, with whatever the caller
	// has made ready to move with it (the cursor); false: it had moved.
	commit func(ctx context.Context, old, new string) (bool, error)
	// mirror is the customer's catalog; nil for none.
	mirror Mirror
	// mirrored is the state the mirror's table is in (Mirror.State); a
	// commit from any other isn't forwarded, and the run syncs it at the
	// end.
	mirrored string

	meta    table.Metadata
	current string // the metadata file
	version int
}

var versioned = regexp.MustCompile(`/v([0-9]+)\.metadata\.json$`)

func (c *catalog) ident() table.Identifier { return table.Identifier{"hagane", c.name} }

func (c *catalog) fsys(context.Context) (icebergio.IO, error) { return c.fio, nil }

func (c *catalog) writer() (icebergio.WriteFileIO, error) {
	w, ok := c.fio.(icebergio.WriteFileIO)
	if !ok {
		return nil, errors.New("the table's file system can't be written")
	}
	return w, nil
}

// open loads the table at current, making it with sc and spec if there is
// none yet.
func (c *catalog) open(ctx context.Context, current string, sc *iceberg.Schema, spec iceberg.PartitionSpec) (*table.Table, error) {
	if current != "" {
		m := versioned.FindStringSubmatch(current)
		if m == nil {
			return nil, fmt.Errorf("metadata file %s isn't Hagane's", current)
		}
		c.version, _ = strconv.Atoi(m[1])
		tbl, err := table.NewFromLocation(ctx, c.ident(), current, c.fsys, c)
		if err != nil {
			return nil, err
		}
		c.meta, c.current = tbl.Metadata(), current
		return tbl, nil
	}
	if _, err := c.fio.Open(ctx, c.hintPath()); err == nil {
		return nil, fmt.Errorf("a table is already at %s; choose another warehouse, or remove it", c.loc)
	} else if !errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("look for a table at %s: %w", c.loc, err)
	}
	meta, err := table.NewMetadata(sc, &spec, table.UnsortedSortOrder, c.loc, c.props)
	if err != nil {
		return nil, err
	}
	if err := c.write(ctx, meta, ""); err != nil {
		return nil, err
	}
	return table.New(c.ident(), c.meta, c.current, c.fsys, c), nil
}

func (c *catalog) hintPath() string { return c.loc + "/metadata/version-hint.text" }

// write writes meta as the next version and moves the pointer to it from
// old; a pointer that moved meanwhile is a failed commit.
func (c *catalog) write(ctx context.Context, meta table.Metadata, old string) error {
	w, err := c.writer()
	if err != nil {
		return err
	}
	b, err := json.Marshal(meta)
	if err != nil {
		return err
	}
	v := c.version + 1
	loc := c.loc + "/metadata/" + path.Base(fmt.Sprintf("v%d.metadata.json", v))
	if err := w.WriteFile(ctx, loc, b); err != nil {
		return fmt.Errorf("write %s: %w", loc, err)
	}
	ok, err := c.commit(ctx, old, loc)
	if err != nil {
		return err
	}
	if !ok {
		_ = w.Remove(context.WithoutCancel(ctx), loc)
		return fmt.Errorf("%w: the export moved on", table.ErrCommitFailed)
	}
	c.meta, c.current, c.version = meta, loc, v
	// For readers that find the table by its location. Best effort: the
	// next commit writes it again.
	_ = w.WriteFile(ctx, c.hintPath(), []byte(strconv.Itoa(v)))
	return nil
}

// LoadTable implements table.CatalogIO.
func (c *catalog) LoadTable(ctx context.Context, _ table.Identifier) (*table.Table, error) {
	return table.NewFromLocation(ctx, c.ident(), c.current, c.fsys, c)
}

// CommitTable implements table.CatalogIO.
func (c *catalog) CommitTable(ctx context.Context, _ table.Identifier, reqs []table.Requirement, updates []table.Update) (table.Metadata, string, error) {
	for _, r := range reqs {
		if err := r.Validate(c.meta); err != nil {
			return nil, "", fmt.Errorf("%w: %w", table.ErrCommitFailed, err)
		}
	}
	meta, err := table.UpdateTableMetadata(c.meta, updates, c.current)
	if err != nil {
		return nil, "", err
	}
	if meta.Location() != c.meta.Location() || !strings.Contains(meta.Location(), "://") {
		return nil, "", errors.New("the table's location can't change")
	}
	old, was := c.current, c.inSync()
	if err := c.write(ctx, meta, old); err != nil {
		return nil, "", err
	}
	// The customer's catalog follows, if it was where Hagane was. If it
	// fails, the run syncs it at the end.
	if was && old != "" {
		if err := c.mirror.Forward(ctx, c.name, old, c.current, reqs, updates); err == nil {
			c.mirrored = c.mirror.State(c.meta, c.current)
		}
	}
	return c.meta, c.current, nil
}

// inSync says whether the customer's catalog has the table as Hagane has.
func (c *catalog) inSync() bool {
	return c.mirror != nil && c.mirrored != "" && c.meta != nil && c.mirrored == c.mirror.State(c.meta, c.current)
}
