// Package graphindex is the client daemon's snapshot of one commit's code
// graph (docs/decisions/client-graph-index.md, "The snapshot file"): a
// file of fixed-width little-endian records that is mapped and read in
// place, written once and never modified.
//
// Layout:
//
//	header   magic, format version, counts, section offsets, checksum
//	strings  every string once, referenced by (offset, length)
//	files    one record per file: path, language, git blob id, redacted SHA-256
//	nodes    one record per node, in key byte order
//
// Nodes are kept in key byte order, the order the server lists node
// statistics in (NodeStats), so the statistics line up with the nodes by
// position and a key is found by binary search. Each node also carries
// its lowercased name, qualified name and key, which name lookups compare
// against without decoding.
package graphindex

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"math"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
)

// Version is the format version; a file of another version is not read.
// 2 added the node record's measures.
const Version = 2

var magic = [8]byte{'C', 'B', 'G', 'R', 'A', 'P', 'H', 0}

const (
	headerSize = 64
	refSize    = 8
	fileSize   = 4 * refSize
	// key, name, qualified, lname, lqualified, lkey, signature, summary,
	// kind, test (10 refs), then file, start, end, calls, measures. calls
	// was spare (always 0) before it held Node.Calls, so older files read
	// as none. measures is Node.Complexity in the low 16 bits and
	// Node.Nesting in the high 16, each capped at 65535; on a file node,
	// which has neither, it is Node.Imports, so older files read as none.
	nodeSize = 10*refSize + 5*4
)

// File is one file of the snapshot.
type File struct {
	Path, Language string
	// GitBlob is the file's git blob id at the commit.
	GitBlob string
	// SHA is the hex SHA-256 of the redacted file, as the server stores
	// it, where the sync computed one (scopes in full source mode); empty
	// otherwise.
	SHA string
}

// Node is one node of the snapshot, as ingest stores it
// (codegraph.StoredNodes).
type Node struct {
	Key, Kind, Name, QualifiedName string
	Signature, Summary             string
	// File indexes Snapshot.Files.
	File       int
	Start, End int
	// Test is the node's test info as "kind\x00framework\x00id", or "".
	Test string
	// Calls is, for a file node, its calls with an unknown target, and for
	// any other node the calls naming it that were not linked
	// (codegraph.AttrUnresolvedCalls, AttrUnlinkedCalls).
	Calls int
	// Complexity and Nesting are a function's measures
	// (codegraph.AttrComplexity, AttrNesting); 0 for straight-line code.
	Complexity, Nesting int
	// Imports is, for a file node (kind file), its relative imports that
	// matched no file (codegraph.AttrUnresolvedImports). It is stored in
	// place of the measures, which a file never has.
	Imports int
}

// isFile reports whether a node of kind and key, in file path, is a file
// node, whose measures word holds Imports.
func isFile(kind, key, path string) bool { return kind == "file" && key == path }

// Snapshot is what Write stores.
type Snapshot struct {
	Commit, Extractor string
	Files             []File
	Nodes             []Node
}

// Write stores s at path: to a temporary file in the same directory,
// synced, then renamed into place, so a reader never sees part of one.
// Nodes are sorted by key; keys must be unique.
func Write(path string, s Snapshot) error {
	b, err := encode(s)
	if err != nil {
		return err
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".graph-*.tmp")
	if err != nil {
		return err
	}
	tmp := f.Name()
	_, err = f.Write(b)
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(tmp, path)
	}
	if err != nil {
		_ = os.Remove(tmp)
	}
	return err
}

type stringTable struct {
	buf bytes.Buffer
	at  map[string]uint32
}

func (t *stringTable) ref(s string) [2]uint32 {
	if s == "" {
		return [2]uint32{}
	}
	if off, ok := t.at[s]; ok {
		return [2]uint32{off, clampU32(len(s))}
	}
	off := clampU32(t.buf.Len())
	t.buf.WriteString(s)
	t.at[s] = off
	return [2]uint32{off, clampU32(len(s))}
}

// clampU32 is v clamped to the uint32 range. Offsets and lengths are
// clamped only in a snapshot encode then refuses as too large.
func clampU32(v int) uint32 {
	switch {
	case v < 0:
		return 0
	case uint64(v) > math.MaxUint32:
		return math.MaxUint32
	}
	return uint32(v)
}

func encode(s Snapshot) ([]byte, error) {
	nodes := slices.Clone(s.Nodes)
	slices.SortFunc(nodes, func(a, b Node) int { return strings.Compare(a.Key, b.Key) })
	for i := 1; i < len(nodes); i++ {
		if nodes[i].Key == nodes[i-1].Key {
			return nil, fmt.Errorf("graph snapshot: key %q appears twice", nodes[i].Key)
		}
	}
	st := &stringTable{at: map[string]uint32{}}
	// The strings go first in the file but are collected while encoding
	// the records.
	files := make([]byte, 0, len(s.Files)*fileSize)
	put := func(b []byte, r [2]uint32) []byte {
		b = binary.LittleEndian.AppendUint32(b, r[0])
		return binary.LittleEndian.AppendUint32(b, r[1])
	}
	for _, f := range s.Files {
		for _, v := range []string{f.Path, f.Language, f.GitBlob, f.SHA} {
			files = put(files, st.ref(v))
		}
	}
	recs := make([]byte, 0, len(nodes)*nodeSize)
	for _, n := range nodes {
		if n.File < 0 || n.File >= len(s.Files) {
			return nil, fmt.Errorf("graph snapshot: node %q names file %d of %d", n.Key, n.File, len(s.Files))
		}
		for _, v := range []string{n.Key, n.Name, n.QualifiedName, strings.ToLower(n.Name), strings.ToLower(n.QualifiedName),
			strings.ToLower(n.Key), n.Signature, n.Summary, n.Kind, n.Test} {
			recs = put(recs, st.ref(v))
		}
		for _, v := range []int{n.File, n.Start, n.End, n.Calls} {
			recs = binary.LittleEndian.AppendUint32(recs, clampU32(v))
		}
		measures := clampU32(min(n.Complexity, 0xffff)) | clampU32(min(n.Nesting, 0xffff))<<16
		if isFile(n.Kind, n.Key, s.Files[n.File].Path) {
			measures = clampU32(n.Imports)
		}
		recs = binary.LittleEndian.AppendUint32(recs, measures)
	}
	commit, extractor := st.ref(s.Commit), st.ref(s.Extractor)
	strs := st.buf.Bytes()
	// Every offset in the file is a uint32.
	if uint64(headerSize)+uint64(len(strs))+uint64(len(files))+uint64(len(recs)) > math.MaxUint32 {
		return nil, errors.New("graph snapshot: larger than 4 GiB")
	}

	out := make([]byte, headerSize, headerSize+len(strs)+len(files)+len(recs))
	copy(out, magic[:])
	le := binary.LittleEndian
	le.PutUint32(out[8:], Version)
	le.PutUint32(out[12:], clampU32(len(s.Files)))
	le.PutUint32(out[16:], clampU32(len(nodes)))
	stringsAt := uint32(headerSize)
	filesAt := stringsAt + clampU32(len(strs))
	nodesAt := filesAt + clampU32(len(files))
	le.PutUint32(out[20:], stringsAt)
	le.PutUint32(out[24:], filesAt)
	le.PutUint32(out[28:], nodesAt)
	le.PutUint32(out[32:], commit[0])
	le.PutUint32(out[36:], commit[1])
	le.PutUint32(out[40:], extractor[0])
	le.PutUint32(out[44:], extractor[1])
	out = append(append(append(out, strs...), files...), recs...)
	le.PutUint32(out[48:], crc32.Checksum(out[headerSize:], crc32.MakeTable(crc32.Castagnoli)))
	return out, nil
}

// Index is an open snapshot. Its methods are safe for concurrent use
// until Close.
type Index struct {
	data    []byte
	unmap   func() error
	strs    []byte
	files   []byte
	nodes   []byte
	nFiles  int
	nNodes  int
	commit  string
	extract string
}

// ErrFormat means the file is not a snapshot this version can read.
var ErrFormat = errors.New("not a graph snapshot of this format")

// Open maps the snapshot at path, or reads it into memory where mapping
// is not available, and checks it.
func Open(path string) (*Index, error) {
	data, unmap, err := mapFile(path)
	if err != nil {
		return nil, err
	}
	ix, err := parse(data)
	if err != nil {
		_ = unmap()
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	ix.unmap = unmap
	return ix, nil
}

func parse(data []byte) (*Index, error) {
	if len(data) < headerSize || !bytes.Equal(data[:8], magic[:]) {
		return nil, ErrFormat
	}
	le := binary.LittleEndian
	if le.Uint32(data[8:]) != Version {
		return nil, ErrFormat
	}
	if crc32.Checksum(data[headerSize:], crc32.MakeTable(crc32.Castagnoli)) != le.Uint32(data[48:]) {
		return nil, fmt.Errorf("%w: checksum mismatch", ErrFormat)
	}
	nFiles, nNodes := int(le.Uint32(data[12:])), int(le.Uint32(data[16:]))
	stringsAt, filesAt, nodesAt := int(le.Uint32(data[20:])), int(le.Uint32(data[24:])), int(le.Uint32(data[28:]))
	if stringsAt != headerSize || filesAt < stringsAt || nodesAt != filesAt+nFiles*fileSize ||
		nodesAt+nNodes*nodeSize != len(data) {
		return nil, fmt.Errorf("%w: bad section offsets", ErrFormat)
	}
	ix := &Index{data: data, strs: data[stringsAt:filesAt], files: data[filesAt:nodesAt], nodes: data[nodesAt:],
		nFiles: nFiles, nNodes: nNodes}
	// Every reference must lie within the string table, so later reads
	// need no checks.
	for off := 0; off < len(ix.files); off += refSize {
		if !ix.validRef(ix.files[off:]) {
			return nil, fmt.Errorf("%w: bad string reference", ErrFormat)
		}
	}
	for i := range nNodes {
		rec := ix.nodes[i*nodeSize:]
		for r := range 10 {
			if !ix.validRef(rec[r*refSize:]) {
				return nil, fmt.Errorf("%w: bad string reference", ErrFormat)
			}
		}
		if int(le.Uint32(rec[10*refSize:])) >= nFiles {
			return nil, fmt.Errorf("%w: bad file index", ErrFormat)
		}
	}
	var hdr [16]byte
	copy(hdr[:], data[32:48])
	if !ix.validRef(hdr[0:]) || !ix.validRef(hdr[8:]) {
		return nil, fmt.Errorf("%w: bad string reference", ErrFormat)
	}
	ix.commit, ix.extract = string(ix.bytes(hdr[0:])), string(ix.bytes(hdr[8:]))
	return ix, nil
}

func (ix *Index) validRef(b []byte) bool {
	off, n := uint64(binary.LittleEndian.Uint32(b)), uint64(binary.LittleEndian.Uint32(b[4:]))
	return off+n <= uint64(len(ix.strs))
}

// bytes is the string a reference at b names, in place.
func (ix *Index) bytes(b []byte) []byte {
	off, n := binary.LittleEndian.Uint32(b), binary.LittleEndian.Uint32(b[4:])
	return ix.strs[off : off+n : off+n]
}

// Close unmaps the file. No method may be called after it.
func (ix *Index) Close() error {
	if ix.unmap == nil {
		return nil
	}
	err := ix.unmap()
	ix.unmap, ix.data, ix.strs, ix.files, ix.nodes = nil, nil, nil, nil, nil
	return err
}

// Commit and Extractor say what the snapshot was built from.
func (ix *Index) Commit() string    { return ix.commit }
func (ix *Index) Extractor() string { return ix.extract }

// Len is the number of nodes.
func (ix *Index) Len() int { return ix.nNodes }

// Field selects one of a node's strings.
type Field int

const (
	Key Field = iota
	Name
	QualifiedName
	LowerName
	LowerQualifiedName
	LowerKey
	Signature
	Summary
	Kind
	Test
)

// Bytes is node i's field f in place: valid until Close, never to be
// modified.
func (ix *Index) Bytes(i int, f Field) []byte {
	return ix.bytes(ix.nodes[i*nodeSize+int(f)*refSize:])
}

// String is node i's field f, copied.
func (ix *Index) String(i int, f Field) string { return string(ix.Bytes(i, f)) }

// Lines are node i's start and end lines (0 when unknown) and its file.
func (ix *Index) Lines(i int) (file, start, end int) {
	rec := ix.nodes[i*nodeSize+10*refSize:]
	le := binary.LittleEndian
	return int(le.Uint32(rec)), int(le.Uint32(rec[4:])), int(le.Uint32(rec[8:]))
}

// Calls is node i's Node.Calls.
func (ix *Index) Calls(i int) int {
	return int(binary.LittleEndian.Uint32(ix.nodes[i*nodeSize+10*refSize+12:]))
}

// Measures are node i's Node.Complexity and Node.Nesting, and for a file
// node its Node.Imports.
func (ix *Index) Measures(i int) (complexity, nesting, imports int) {
	v := binary.LittleEndian.Uint32(ix.nodes[i*nodeSize+10*refSize+16:])
	if file, _, _ := ix.Lines(i); file < ix.nFiles && ix.String(i, Kind) == "file" && ix.String(i, Key) == string(ix.FilePath(file)) {
		return 0, 0, int(v)
	}
	return int(v & 0xffff), int(v >> 16), 0
}

// Node is node i, copied.
func (ix *Index) Node(i int) Node {
	file, start, end := ix.Lines(i)
	n := Node{Key: ix.String(i, Key), Kind: ix.String(i, Kind), Name: ix.String(i, Name),
		QualifiedName: ix.String(i, QualifiedName), Signature: ix.String(i, Signature), Summary: ix.String(i, Summary),
		File: file, Start: start, End: end, Test: ix.String(i, Test), Calls: ix.Calls(i)}
	n.Complexity, n.Nesting, n.Imports = ix.Measures(i)
	return n
}

// FileCount is the number of files.
func (ix *Index) FileCount() int { return ix.nFiles }

// File is file i, copied.
func (ix *Index) File(i int) File {
	rec := ix.files[i*fileSize:]
	return File{Path: string(ix.bytes(rec)), Language: string(ix.bytes(rec[refSize:])),
		GitBlob: string(ix.bytes(rec[2*refSize:])), SHA: string(ix.bytes(rec[3*refSize:]))}
}

// FilePath is file i's path in place.
func (ix *Index) FilePath(i int) []byte { return ix.bytes(ix.files[i*fileSize:]) }

// Find returns the index of the node with key, by binary search.
func (ix *Index) Find(key string) (int, bool) {
	k := []byte(key)
	i := sort.Search(ix.nNodes, func(i int) bool { return bytes.Compare(ix.Bytes(i, Key), k) >= 0 })
	return i, i < ix.nNodes && bytes.Equal(ix.Bytes(i, Key), k)
}
