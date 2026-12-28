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
	"time"

	"github.com/apache/iceberg-go"
	icebergio "github.com/apache/iceberg-go/io"
	"github.com/apache/iceberg-go/table"

	"github.com/hyperspike/hagane/internal/store/db"
)

// catalog is iceberg-go's CatalogIO over Hagane's database: one table, its
// pointer in audit_lakes.
type catalog struct {
	q     *db.Queries
	d     db.AuditLakesDueRow
	props iceberg.Properties
	now   func() time.Time

	meta    table.Metadata
	current string // the metadata file
	version int
	through int64 // the table's through_seq when opened
	next    int64 // through_seq after the next commit (an append)
}

var ident = table.Identifier{"hagane", Table}

var versioned = regexp.MustCompile(`/v([0-9]+)\.metadata\.json$`)

func (c *catalog) location() string { return Location(c.d.Warehouse) }

func (c *catalog) fsys(ctx context.Context) (icebergio.IO, error) {
	return icebergio.LoadFS(ctx, c.props, c.location())
}

func (c *catalog) writer(ctx context.Context) (icebergio.WriteFileIO, error) {
	f, err := c.fsys(ctx)
	if err != nil {
		return nil, err
	}
	w, ok := f.(icebergio.WriteFileIO)
	if !ok {
		return nil, errors.New("the table's file system can't be written")
	}
	return w, nil
}

// open loads the table, making it if the export has none yet.
func (c *catalog) open(ctx context.Context) (*table.Table, error) {
	c.through = c.d.ThroughSeq
	if c.d.MetadataLocation != "" {
		m := versioned.FindStringSubmatch(c.d.MetadataLocation)
		if m == nil {
			return nil, fmt.Errorf("metadata file %s isn't Hagane's", c.d.MetadataLocation)
		}
		c.version, _ = strconv.Atoi(m[1])
		tbl, err := table.NewFromLocation(ctx, ident, c.d.MetadataLocation, c.fsys, c)
		if err != nil {
			return nil, err
		}
		c.meta, c.current = tbl.Metadata(), c.d.MetadataLocation
		// The snapshot says how far it got, with the pointer: they move
		// together, so they agree.
		if s := tbl.CurrentSnapshot(); s != nil && s.Summary != nil {
			if v, ok := s.Summary.Properties["hagane.through-seq"]; ok {
				if n, err := strconv.ParseInt(v, 10, 64); err == nil && n > c.through {
					return nil, fmt.Errorf("the table is through %d, Hagane's record of it %d", n, c.through)
				}
			}
		}
		return tbl, nil
	}
	f, err := c.fsys(ctx)
	if err != nil {
		return nil, err
	}
	if _, err := f.Open(ctx, c.hintPath()); err == nil {
		return nil, fmt.Errorf("a table is already at %s; choose another warehouse, or remove it", c.location())
	} else if !errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("look for a table at %s: %w", c.location(), err)
	}
	sc := Schema()
	spec, err := Spec(sc)
	if err != nil {
		return nil, err
	}
	meta, err := table.NewMetadata(sc, &spec, table.UnsortedSortOrder, c.location(), iceberg.Properties{
		table.PropertyFormatVersion: "2", table.ParquetCompressionKey: "zstd",
		"hagane.enterprise": c.d.Slug, "hagane.chain": "sha256(prev_hash || canonical)"})
	if err != nil {
		return nil, err
	}
	if err := c.write(ctx, meta, ""); err != nil {
		return nil, err
	}
	return table.New(ident, c.meta, c.current, c.fsys, c), nil
}

func (c *catalog) hintPath() string { return c.location() + "/metadata/version-hint.text" }

// write writes meta as the next version and moves the pointer to it from
// old; a pointer that moved meanwhile is a failed commit.
func (c *catalog) write(ctx context.Context, meta table.Metadata, old string) error {
	w, err := c.writer(ctx)
	if err != nil {
		return err
	}
	b, err := json.Marshal(meta)
	if err != nil {
		return err
	}
	v := c.version + 1
	loc := c.location() + "/metadata/" + path.Base(fmt.Sprintf("v%d.metadata.json", v))
	if err := w.WriteFile(ctx, loc, b); err != nil {
		return fmt.Errorf("write %s: %w", loc, err)
	}
	through := max(c.next, c.through)
	ok, err := c.q.AuditLakeCommit(ctx, db.AuditLakeCommitParams{EnterpriseID: c.d.EnterpriseID, Generation: c.d.Generation,
		Old: old, New: loc, Through: through, At: c.now().UTC()})
	if err != nil {
		return err
	}
	if !ok {
		_ = w.Remove(context.WithoutCancel(ctx), loc)
		return fmt.Errorf("%w: the export moved on", table.ErrCommitFailed)
	}
	c.meta, c.current, c.version, c.through, c.next = meta, loc, v, through, 0
	// For readers that find the table by its location. Best effort: the
	// next commit writes it again.
	_ = w.WriteFile(ctx, c.hintPath(), []byte(strconv.Itoa(v)))
	return nil
}

// LoadTable implements table.CatalogIO.
func (c *catalog) LoadTable(ctx context.Context, _ table.Identifier) (*table.Table, error) {
	return table.NewFromLocation(ctx, ident, c.current, c.fsys, c)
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
	if meta.Location() != c.meta.Location() || !strings.HasPrefix(meta.Location(), "s3://") {
		return nil, "", errors.New("the table's location can't change")
	}
	if err := c.write(ctx, meta, c.current); err != nil {
		return nil, "", err
	}
	return c.meta, c.current, nil
}
