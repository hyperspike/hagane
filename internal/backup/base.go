package backup

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/s3"
)

// BaseBackup is one base backup a catalog lists. A restore to a point
// starts from a base backup that ended before it, on its timeline or an
// earlier one, and replays WAL from there.
type BaseBackup struct {
	Name     string    `json:"name"`
	Timeline uint32    `json:"timeline"`
	StartLSN uint64    `json:"start_lsn"`
	StopLSN  uint64    `json:"stop_lsn"`
	Started  time.Time `json:"started_at"`
	Finished time.Time `json:"finished_at"`
}

// Before says whether a restore to p can start from b: b ended before p,
// on p's timeline or one before it.
func (b BaseBackup) Before(p Point) bool {
	lsn, err := ParseLSN(p.LSN)
	if err != nil || p.Timeline < 1 {
		return false
	}
	tl := uint32(p.Timeline)
	return b.Timeline < tl || b.Timeline == tl && b.StopLSN <= lsn
}

// Catalog lists a database's base backups: WAL-G's, pgBackRest's, or the
// backup history files Postgres archives with its WAL.
type Catalog interface {
	BaseBackups(ctx context.Context) ([]BaseBackup, error)
	// String is where it reads them, for status.
	String() string
}

// ParseLSN reads an LSN as Postgres writes it, such as 0/3000148.
func ParseLSN(s string) (uint64, error) {
	hi, lo, ok := strings.Cut(s, "/")
	if !ok {
		return 0, fmt.Errorf("backup: %q isn't an LSN", s)
	}
	h, err := strconv.ParseUint(hi, 16, 32)
	if err != nil {
		return 0, fmt.Errorf("backup: %q isn't an LSN", s)
	}
	l, err := strconv.ParseUint(lo, 16, 32)
	if err != nil {
		return 0, fmt.Errorf("backup: %q isn't an LSN", s)
	}
	return h<<32 | l, nil
}

// timelineOf is the timeline of a WAL file's name.
func timelineOf(walFile string) (uint32, error) {
	if len(walFile) < 8 {
		return 0, fmt.Errorf("backup: %q isn't a WAL file", walFile)
	}
	tl, err := strconv.ParseUint(walFile[:8], 16, 32)
	return uint32(tl), err
}

// CatalogOptions configure the object stores catalogs read: an
// S3-compatible endpoint, path-style addressing, and a region. The AWS
// default chain gives the credentials.
type CatalogOptions struct {
	Endpoint  string
	PathStyle bool
	Region    string
}

// ParseCatalog reads a catalog's setting: kind:location, where kind is
//
//	wal-g       WAL-G's backups (WALG_S3_PREFIX): its basebackups_005/ sentinels
//	pgbackrest  pgBackRest's repository, with #stanza: its backup.info
//	archive     a WAL archive of plain files (an archive_command such as cp):
//	            the backup history files Postgres archives with the WAL
//
// and location is s3://bucket/prefix or file:///path. An s3:// location
// may carry endpoint, path_style=1 and region in its query, over o's.
func ParseCatalog(ctx context.Context, setting string, o CatalogOptions) (Catalog, error) {
	kind, loc, ok := strings.Cut(setting, ":")
	if !ok {
		return nil, fmt.Errorf("backup: catalog %q isn't kind:location (wal-g, pgbackrest or archive)", setting)
	}
	loc, stanza, _ := strings.Cut(loc, "#")
	objs, err := openObjects(ctx, loc, o)
	if err != nil {
		return nil, err
	}
	name := kind + ":" + objs.String()
	switch kind {
	case "wal-g":
		return &walG{objs: objs, name: name, seen: map[string]BaseBackup{}}, nil
	case "pgbackrest":
		if stanza == "" {
			return nil, fmt.Errorf("backup: catalog %q needs its stanza: pgbackrest:<location>#<stanza>", setting)
		}
		return &pgBackRest{objs: objs, name: name + "#" + stanza, stanza: stanza}, nil
	case "archive":
		return &historyFiles{objs: objs, name: name, seen: map[string]BaseBackup{}}, nil
	}
	return nil, fmt.Errorf("backup: catalog kind %q isn't wal-g, pgbackrest or archive", kind)
}

// objects is where a catalog's files are: a bucket's prefix or a
// directory. Keys are relative to it.
type objects interface {
	list(ctx context.Context, prefix string, fn func(key string) error) error
	get(ctx context.Context, key string) ([]byte, error)
	String() string
}

// maxObject caps what a catalog reads of one file.
const maxObject = 4 << 20

func openObjects(ctx context.Context, loc string, o CatalogOptions) (objects, error) {
	u, err := url.Parse(loc)
	if err != nil {
		return nil, fmt.Errorf("backup: catalog location %q: %w", loc, err)
	}
	switch u.Scheme {
	case "file":
		if !filepath.IsAbs(u.Path) {
			return nil, fmt.Errorf("backup: catalog location %q isn't file:///absolute/path", loc)
		}
		return dirObjects{root: filepath.Clean(u.Path)}, nil
	case "s3":
		if u.Host == "" {
			return nil, fmt.Errorf("backup: catalog location %q isn't s3://bucket/prefix", loc)
		}
		q := u.Query()
		if v := q.Get("endpoint"); v != "" {
			o.Endpoint = v
		}
		if v := q.Get("path_style"); v != "" {
			o.PathStyle = v == "1" || v == "true"
		}
		if v := q.Get("region"); v != "" {
			o.Region = v
		}
		var opts []func(*config.LoadOptions) error
		if o.Region != "" {
			opts = append(opts, config.WithRegion(o.Region))
		}
		cfg, err := config.LoadDefaultConfig(ctx, opts...)
		if err != nil {
			return nil, err
		}
		client := s3.NewFromConfig(cfg, func(so *s3.Options) {
			so.UsePathStyle = o.PathStyle
			if o.Endpoint != "" {
				so.BaseEndpoint = aws.String(o.Endpoint)
			}
		})
		return s3Objects{client: client, bucket: u.Host, root: strings.Trim(u.Path, "/")}, nil
	}
	return nil, fmt.Errorf("backup: catalog location %q is neither s3:// nor file://", loc)
}

type dirObjects struct{ root string }

func (d dirObjects) String() string { return "file://" + d.root }

func (d dirObjects) list(ctx context.Context, prefix string, fn func(string) error) error {
	start := filepath.Join(d.root, filepath.FromSlash(prefix))
	err := filepath.WalkDir(start, func(p string, e fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if e.IsDir() {
			return nil
		}
		rel, err := filepath.Rel(d.root, p)
		if err != nil {
			return err
		}
		return fn(filepath.ToSlash(rel))
	})
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return err
}

func (d dirObjects) get(_ context.Context, key string) ([]byte, error) {
	f, err := os.Open(filepath.Join(d.root, filepath.FromSlash(key)))
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	return io.ReadAll(io.LimitReader(f, maxObject))
}

type s3Objects struct {
	client       *s3.Client
	bucket, root string
}

func (s s3Objects) String() string { return "s3://" + s.bucket + "/" + s.root }

func (s s3Objects) key(k string) string {
	if s.root == "" {
		return k
	}
	return s.root + "/" + k
}

func (s s3Objects) list(ctx context.Context, prefix string, fn func(string) error) error {
	p := s3.NewListObjectsV2Paginator(s.client, &s3.ListObjectsV2Input{Bucket: aws.String(s.bucket), Prefix: aws.String(s.key(prefix))})
	for p.HasMorePages() {
		page, err := p.NextPage(ctx)
		if err != nil {
			return err
		}
		for _, o := range page.Contents {
			k := aws.ToString(o.Key)
			if s.root != "" {
				k = strings.TrimPrefix(k, s.root+"/")
			}
			if err := fn(k); err != nil {
				return err
			}
		}
	}
	return nil
}

func (s s3Objects) get(ctx context.Context, key string) ([]byte, error) {
	out, err := s.client.GetObject(ctx, &s3.GetObjectInput{Bucket: aws.String(s.bucket), Key: aws.String(s.key(key))})
	if err != nil {
		return nil, err
	}
	defer func() { _ = out.Body.Close() }()
	return io.ReadAll(io.LimitReader(out.Body, maxObject))
}

// walG reads WAL-G's backup stop sentinels, which it writes once a
// backup is complete: basebackups_005/base_<WAL file>_backup_stop_sentinel.json.
type walG struct {
	objs objects
	name string
	mu   sync.Mutex
	seen map[string]BaseBackup // sentinels don't change
}

func (w *walG) String() string { return w.name }

const walGSentinel = "_backup_stop_sentinel.json"

func (w *walG) BaseBackups(ctx context.Context) ([]BaseBackup, error) {
	var keys []string
	if err := w.objs.list(ctx, "basebackups_005/", func(k string) error {
		if rest, ok := strings.CutPrefix(k, "basebackups_005/"); ok && !strings.Contains(rest, "/") && strings.HasSuffix(rest, walGSentinel) {
			keys = append(keys, k)
		}
		return nil
	}); err != nil {
		return nil, err
	}
	var out []BaseBackup
	for _, k := range keys {
		w.mu.Lock()
		b, ok := w.seen[k]
		w.mu.Unlock()
		if !ok {
			body, err := w.objs.get(ctx, k)
			if err != nil {
				return nil, fmt.Errorf("%s: %w", k, err)
			}
			if b, err = parseWalGSentinel(strings.TrimSuffix(strings.TrimPrefix(k, "basebackups_005/"), walGSentinel), body); err != nil {
				return nil, fmt.Errorf("%s: %w", k, err)
			}
			w.mu.Lock()
			w.seen[k] = b
			w.mu.Unlock()
		}
		out = append(out, b)
	}
	return sortBackups(out), nil
}

func parseWalGSentinel(name string, body []byte) (BaseBackup, error) {
	var s struct {
		LSN        *uint64   `json:"LSN"`
		FinishLSN  *uint64   `json:"FinishLSN"`
		StartTime  time.Time `json:"StartTime"`
		FinishTime time.Time `json:"FinishTime"`
	}
	if err := json.Unmarshal(body, &s); err != nil {
		return BaseBackup{}, err
	}
	if s.LSN == nil || s.FinishLSN == nil {
		return BaseBackup{}, errors.New("not a WAL-G sentinel: no LSN or FinishLSN")
	}
	wal, ok := strings.CutPrefix(name, "base_")
	if !ok || len(wal) < 24 {
		return BaseBackup{}, fmt.Errorf("%q isn't a WAL-G backup's name", name)
	}
	tl, err := timelineOf(wal)
	if err != nil {
		return BaseBackup{}, err
	}
	return BaseBackup{Name: name, Timeline: tl, StartLSN: *s.LSN, StopLSN: *s.FinishLSN, Started: s.StartTime, Finished: s.FinishTime}, nil
}

// pgBackRest reads a stanza's backup.info, which lists its backups.
type pgBackRest struct {
	objs         objects
	name, stanza string
}

func (p *pgBackRest) String() string { return p.name }

func (p *pgBackRest) BaseBackups(ctx context.Context) ([]BaseBackup, error) {
	body, err := p.objs.get(ctx, "backup/"+p.stanza+"/backup.info")
	if err != nil {
		return nil, err
	}
	return parseBackupInfo(body)
}

// parseBackupInfo reads backup.info's [backup:current] section: a line
// per backup, its label = a JSON object.
func parseBackupInfo(body []byte) ([]BaseBackup, error) {
	var out []BaseBackup
	section := ""
	sc := bufio.NewScanner(bytes.NewReader(body))
	sc.Buffer(make([]byte, 64<<10), maxObject)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
			section = line
			continue
		}
		if section != "[backup:current]" || line == "" {
			continue
		}
		label, value, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		var b struct {
			ArchiveStart string `json:"backup-archive-start"`
			LSNStart     string `json:"backup-lsn-start"`
			LSNStop      string `json:"backup-lsn-stop"`
			Start        int64  `json:"backup-timestamp-start"`
			Stop         int64  `json:"backup-timestamp-stop"`
			Error        bool   `json:"backup-error"`
		}
		if err := json.Unmarshal([]byte(value), &b); err != nil {
			return nil, fmt.Errorf("backup.info: %s: %w", label, err)
		}
		if b.Error {
			continue // pgBackRest found it damaged
		}
		tl, err := timelineOf(b.ArchiveStart)
		if err != nil {
			return nil, fmt.Errorf("backup.info: %s: %w", label, err)
		}
		start, err := ParseLSN(b.LSNStart)
		if err != nil {
			return nil, fmt.Errorf("backup.info: %s: %w", label, err)
		}
		stop, err := ParseLSN(b.LSNStop)
		if err != nil {
			return nil, fmt.Errorf("backup.info: %s: %w", label, err)
		}
		out = append(out, BaseBackup{Name: label, Timeline: tl, StartLSN: start, StopLSN: stop,
			Started: time.Unix(b.Start, 0).UTC(), Finished: time.Unix(b.Stop, 0).UTC()})
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	return sortBackups(out), nil
}

// historyFiles reads the backup history files Postgres writes at the end
// of every base backup and archives with its WAL:
// <WAL file>.<offset>.backup, uncompressed.
type historyFiles struct {
	objs objects
	name string
	mu   sync.Mutex
	seen map[string]BaseBackup
}

func (h *historyFiles) String() string { return h.name }

var historyFile = regexp.MustCompile(`(^|/)[0-9A-F]{24}\.[0-9A-F]{8}\.backup$`)

func (h *historyFiles) BaseBackups(ctx context.Context) ([]BaseBackup, error) {
	var keys []string
	if err := h.objs.list(ctx, "", func(k string) error {
		if historyFile.MatchString(k) {
			keys = append(keys, k)
		}
		return nil
	}); err != nil {
		return nil, err
	}
	var out []BaseBackup
	for _, k := range keys {
		h.mu.Lock()
		b, ok := h.seen[k]
		h.mu.Unlock()
		if !ok {
			body, err := h.objs.get(ctx, k)
			if err != nil {
				return nil, fmt.Errorf("%s: %w", k, err)
			}
			if b, err = parseHistoryFile(body); err != nil {
				return nil, fmt.Errorf("%s: %w", k, err)
			}
			h.mu.Lock()
			h.seen[k] = b
			h.mu.Unlock()
		}
		out = append(out, b)
	}
	return sortBackups(out), nil
}

// historyLine is a backup history file's WAL location line:
// START WAL LOCATION: 0/6000028 (file 000000010000000000000006).
var historyLine = regexp.MustCompile(`^(START|STOP) WAL LOCATION: ([0-9A-F]+/[0-9A-F]+) \(file ([0-9A-F]{24})\)$`)

func parseHistoryFile(body []byte) (BaseBackup, error) {
	var b BaseBackup
	var haveStart, haveStop bool
	for line := range strings.Lines(string(body)) {
		line = strings.TrimSpace(line)
		if m := historyLine.FindStringSubmatch(line); m != nil {
			lsn, err := ParseLSN(m[2])
			if err != nil {
				return b, err
			}
			if m[1] == "START" {
				tl, err := timelineOf(m[3])
				if err != nil {
					return b, err
				}
				b.StartLSN, b.Timeline, haveStart = lsn, tl, true
			} else {
				b.StopLSN, haveStop = lsn, true
			}
			continue
		}
		key, value, ok := strings.Cut(line, ": ")
		if !ok {
			continue
		}
		switch key {
		case "LABEL":
			b.Name = value
		case "START TIME", "STOP TIME":
			// In log_timezone: a zone's abbreviation or an offset. A time
			// it can't read is left out: the LSNs are what count.
			t, err := time.Parse("2006-01-02 15:04:05 MST", value)
			if err != nil {
				if t, err = time.Parse("2006-01-02 15:04:05 -07", value); err != nil {
					continue
				}
			}
			if key == "START TIME" {
				b.Started = t.UTC()
			} else {
				b.Finished = t.UTC()
			}
		}
	}
	if !haveStart || !haveStop {
		return b, errors.New("not a backup history file: no START or STOP WAL LOCATION")
	}
	return b, nil
}

func sortBackups(bs []BaseBackup) []BaseBackup {
	slices.SortFunc(bs, func(a, b BaseBackup) int { return a.Finished.Compare(b.Finished) })
	return bs
}
