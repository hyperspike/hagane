package auditlake

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	icecat "github.com/apache/iceberg-go/catalog"
	"github.com/apache/iceberg-go/catalog/rest"
	"github.com/apache/iceberg-go/table"
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/glue"
	gluetypes "github.com/aws/aws-sdk-go-v2/service/glue/types"

	"github.com/hyperspike/hagane/internal/secrets"
	"github.com/hyperspike/hagane/internal/store/db"
)

// Mirror is the customer's own catalog, which Hagane keeps at its own
// pointer: never ahead of it, and behind only until the next run.
type Mirror interface {
	// Where is the state table name is in, in the catalog; "" when the
	// catalog has no such table.
	Where(ctx context.Context, name string) (string, error)
	// State is the state the catalog is in when it has the table Hagane
	// has, meta at loc: for Glue the metadata file, for a REST catalog,
	// which writes metadata files of its own, the table and its current
	// snapshot.
	State(meta table.Metadata, loc string) string
	// Forward applies a commit Hagane made, from old to new, with the
	// requirements and updates Hagane applied.
	Forward(ctx context.Context, name, old, new string, reqs []table.Requirement, updates []table.Update) error
	// Sync puts table name at loc, from at ("" for none).
	Sync(ctx context.Context, name, at, loc string) error
}

// mirrorFor is d's catalog.
func (x *Exporter) mirrorFor(ctx context.Context, d db.AuditLakesDueRow, st *Storage) (Mirror, error) {
	secret := ""
	if d.CatalogAuth != "" {
		s, err := x.opt.Secrets.Open(ctx, d.CatalogSecret, secrets.AAD("audit_lakes", "catalog_secret", d.EnterpriseID.String()))
		if err != nil {
			return nil, fmt.Errorf("the catalog's secret doesn't open: %w", err)
		}
		secret = s
	}
	switch d.Catalog {
	case "glue":
		if st.AWS == nil {
			return nil, errors.New("glue needs an s3 warehouse")
		}
		cfg := st.AWS.Copy()
		return &glueMirror{c: glue.NewFromConfig(cfg, func(o *glue.Options) {
			if d.CatalogUri != "" {
				o.BaseEndpoint = aws.String(d.CatalogUri)
			}
		}), db: d.CatalogNamespace, id: d.CatalogID, warehouse: d.Warehouse}, nil
	case "rest":
		opts := []rest.Option{rest.WithCustomTransport(x.opt.HTTP.Transport)}
		if d.CatalogWarehouse != "" {
			opts = append(opts, rest.WithWarehouseLocation(d.CatalogWarehouse))
		}
		switch d.CatalogAuth {
		case "token":
			opts = append(opts, rest.WithOAuthToken(secret))
		case "oauth2":
			opts = append(opts, rest.WithCredential(secret))
			if d.CatalogScope != "" {
				opts = append(opts, rest.WithScope(d.CatalogScope))
			}
		}
		c, err := rest.NewCatalog(ctx, "customer", d.CatalogUri, opts...)
		if err != nil {
			return nil, fmt.Errorf("the REST catalog: %w", err)
		}
		return &restMirror{c: c, ns: d.CatalogNamespace}, nil
	}
	return nil, fmt.Errorf("unknown catalog %q", d.Catalog)
}

// syncMirror puts the customer's catalog where Hagane is, for each of
// cats, and says what it couldn't.
func (r *run) syncMirror(ctx context.Context, cats []*catalog) string {
	var errs []string
	for _, c := range cats {
		if c.inSync() {
			continue
		}
		if err := r.mirror.Sync(ctx, c.name, c.mirrored, c.current); err != nil {
			errs = append(errs, c.name+": "+err.Error())
			continue
		}
		c.mirrored = c.mirror.State(c.meta, c.current)
	}
	return strings.Join(errs, "; ")
}

// whereMirror reads where the catalog is for each of cats; an error leaves
// the catalog alone this run.
func (r *run) whereMirror(ctx context.Context, cats []*catalog) error {
	for _, c := range cats {
		at, err := r.mirror.Where(ctx, c.name)
		if err != nil {
			for _, c := range cats {
				c.mirror = nil
			}
			r.mirror = nil
			return fmt.Errorf("%s: %w", c.name, err)
		}
		c.mirrored = at
	}
	return nil
}

// --- Glue ---

type glueMirror struct {
	c              *glue.Client
	db, id         string
	warehouse      string
	databaseExists bool
}

func (g *glueMirror) catalogID() *string {
	if g.id == "" {
		return nil
	}
	return aws.String(g.id)
}

func (g *glueMirror) State(_ table.Metadata, loc string) string { return loc }

func (g *glueMirror) Where(ctx context.Context, name string) (string, error) {
	out, err := g.c.GetTable(ctx, &glue.GetTableInput{CatalogId: g.catalogID(), DatabaseName: aws.String(g.db), Name: aws.String(name)})
	var nf *gluetypes.EntityNotFoundException
	if errors.As(err, &nf) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	g.databaseExists = true
	if out.Table == nil {
		return "", nil
	}
	return out.Table.Parameters["metadata_location"], nil
}

func (g *glueMirror) input(name, at, loc string) *gluetypes.TableInput {
	p := map[string]string{"table_type": "ICEBERG", "metadata_location": loc}
	if at != "" {
		p["previous_metadata_location"] = at
	}
	return &gluetypes.TableInput{Name: aws.String(name), TableType: aws.String("EXTERNAL_TABLE"), Parameters: p,
		Description:       aws.String("Hagane's audit lake: " + name),
		StorageDescriptor: &gluetypes.StorageDescriptor{Location: aws.String(TableLocation(g.warehouse, name))}}
}

func (g *glueMirror) Forward(ctx context.Context, name, old, new string, _ []table.Requirement, _ []table.Update) error {
	_, err := g.c.UpdateTable(ctx, &glue.UpdateTableInput{CatalogId: g.catalogID(), DatabaseName: aws.String(g.db),
		TableInput: g.input(name, old, new)})
	return err
}

func (g *glueMirror) Sync(ctx context.Context, name, at, loc string) error {
	if at != "" {
		return g.Forward(ctx, name, at, loc, nil, nil)
	}
	if !g.databaseExists {
		_, err := g.c.CreateDatabase(ctx, &glue.CreateDatabaseInput{CatalogId: g.catalogID(),
			DatabaseInput: &gluetypes.DatabaseInput{Name: aws.String(g.db), Description: aws.String("Hagane's audit lake")}})
		var ae *gluetypes.AlreadyExistsException
		if err != nil && !errors.As(err, &ae) {
			return err
		}
		g.databaseExists = true
	}
	_, err := g.c.CreateTable(ctx, &glue.CreateTableInput{CatalogId: g.catalogID(), DatabaseName: aws.String(g.db),
		TableInput: g.input(name, "", loc)})
	var ae *gluetypes.AlreadyExistsException
	if errors.As(err, &ae) {
		return g.Forward(ctx, name, "", loc, nil, nil)
	}
	return err
}

// --- Iceberg REST ---

type restMirror struct {
	c  *rest.Catalog
	ns string
}

func (m *restMirror) ident(name string) table.Identifier { return table.Identifier{m.ns, name} }

func (m *restMirror) State(meta table.Metadata, _ string) string {
	snap := "none"
	if s := meta.CurrentSnapshot(); s != nil {
		snap = strconv.FormatInt(s.SnapshotID, 10)
	}
	return meta.TableUUID().String() + ":" + snap
}

func (m *restMirror) Where(ctx context.Context, name string) (string, error) {
	t, err := m.c.LoadTable(ctx, m.ident(name))
	if errors.Is(err, icecat.ErrNoSuchTable) || errors.Is(err, icecat.ErrNoSuchNamespace) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return m.State(t.Metadata(), t.MetadataLocation()), nil
}

func (m *restMirror) Forward(ctx context.Context, name, _, _ string, reqs []table.Requirement, updates []table.Update) error {
	_, _, err := m.c.CommitTable(ctx, m.ident(name), reqs, updates)
	return err
}

// Sync registers the table at loc. A table the catalog has elsewhere is
// dropped first, never purged: its files are Hagane's.
func (m *restMirror) Sync(ctx context.Context, name, at, loc string) error {
	if err := m.c.CreateNamespace(ctx, table.Identifier{m.ns}, nil); err != nil && !errors.Is(err, icecat.ErrNamespaceAlreadyExists) {
		return err
	}
	if at != "" {
		if err := m.c.DropTable(ctx, m.ident(name)); err != nil && !errors.Is(err, icecat.ErrNoSuchTable) {
			return err
		}
	}
	_, err := m.c.RegisterTable(ctx, m.ident(name), loc)
	return err
}
