package python

import (
	"path"
	"strings"

	"github.com/hyperspike/hagane/internal/codeboard/extract"
	"github.com/hyperspike/hagane/internal/codeboard/extract/manifest"
	"github.com/hyperspike/hagane/internal/codeboard/extract/resolve"
)

// Modules outside the corpus (docs/decisions/reference-graphs.md): an
// import of a module the corpus does not have imports the dependency node
// of the distribution providing it, when a manifest declares one, and
// each name it binds is an external reference by its full dotted path
// ("requests.Session", "requests.adapters.HTTPAdapter"); uses of the bound
// names in code are references or calls by the same path with the
// attributes after it ("requests.get", "np.array" is "numpy.array").
//
// Which distribution provides a module is not in the import: the top-level
// name is normalized as a distribution name, except for the well-known
// ones that differ (yaml is PyYAML).
//
// For a package's own graph, its __init__.py files list what they make
// public under the package (from .sessions import Session) in
// attrs.reexports, as dotted [alias, target] pairs.

// importDists maps top-level module names to the distributions that
// provide them, where the two differ.
var importDists = map[string]string{
	"yaml": "pyyaml", "bs4": "beautifulsoup4", "PIL": "pillow", "cv2": "opencv-python", "sklearn": "scikit-learn",
	"dateutil": "python-dateutil", "jwt": "pyjwt", "attr": "attrs", "Crypto": "pycryptodome", "dotenv": "python-dotenv",
	"magic": "python-magic", "serial": "pyserial", "usb": "pyusb", "OpenSSL": "pyopenssl", "git": "gitpython",
	"google.protobuf": "protobuf", "jose": "python-jose", "multipart": "python-multipart", "docx": "python-docx",
	"pptx": "python-pptx", "slugify": "python-slugify", "Levenshtein": "python-levenshtein", "zmq": "pyzmq",
	"MySQLdb": "mysqlclient", "psycopg2": "psycopg2-binary", "ldap": "python-ldap", "skimage": "scikit-image",
	"telegram": "python-telegram-bot", "socketio": "python-socketio", "engineio": "python-engineio", "dns": "dnspython",
	"nacl": "pynacl", "gi": "pygobject", "win32api": "pywin32", "markdown": "markdown", "lxml": "lxml",
	"github": "pygithub", "kafka": "kafka-python", "consul": "python-consul", "Bio": "biopython", "fitz": "pymupdf",
}

// distFor is the distribution providing the module dotted.
func distFor(dotted string) string {
	if d, ok := importDists[dotted]; ok {
		return d
	}
	top, _, _ := strings.Cut(dotted, ".")
	if d, ok := importDists[top]; ok {
		return d
	}
	if first, rest, ok := strings.Cut(dotted, "."); ok {
		if d, ok := importDists[first+"."+strings.SplitN(rest, ".", 2)[0]]; ok {
			return d
		}
	}
	return manifest.NormalizePyPI(top)
}

// extern binds local to module (or its attribute sym) outside the corpus,
// and records the import. `import a.b` binds a.
func (f *file) extern(line int, local, module, sym string) {
	if module == "" || strings.HasPrefix(module, ".") {
		return
	}
	full := module
	if sym != "" {
		full += "." + sym
	}
	dep := extract.EcoPyPI + ":" + distFor(module)
	f.refs = append(f.refs, extract.Ref{Src: f.rel, Kind: "imports", Line: line, Dependency: dep})
	if sym != "" {
		f.refs = append(f.refs, extract.Ref{Src: f.rel, Kind: "imports", Line: line, Dependency: dep, Symbol: full})
	}
	if f.ext == nil {
		f.ext = map[string]string{}
	}
	switch {
	case local != "":
		f.ext[local] = full
	case sym == "":
		head, _, _ := strings.Cut(module, ".")
		f.ext[head] = head
	}
}

// externalUses records the uses of names bound to outside modules.
func (f *file) externalUses() {
	if len(f.ext) == 0 {
		return
	}
	use := func(src string, u resolve.Use) {
		if u.From != "" || len(u.Path) == 0 {
			return
		}
		base, ok := f.ext[u.Path[0]]
		if !ok {
			return
		}
		full := strings.Join(append([]string{base}, u.Path[1:]...), ".")
		if full == base && !u.Call {
			return // the module itself, or a bare reference to a bound name
		}
		kind := "references"
		if u.Call {
			kind = "calls"
		}
		f.refs = append(f.refs, extract.Ref{Src: src, Kind: kind, Line: u.Line, Dependency: extract.EcoPyPI + ":" + distFor(base),
			Symbol: full})
	}
	for _, d := range f.mod.Defs {
		for _, u := range d.Uses {
			use(d.Key, u)
		}
	}
	for _, u := range f.mod.Uses {
		use(f.rel, u)
	}
}

// reexport records, in a package's __init__.py, that alias (or, for "*",
// everything) of the module file target's sym (the module itself when
// sym is "") is public under the package.
func (f *file) reexport(alias, target, sym string) {
	if target == "" || f.dotted == "" || path.Base(f.rel) != "__init__.py" {
		return
	}
	to := f.ix.dotted[target]
	if to == "" {
		return
	}
	if sym != "" {
		to += "." + sym
	}
	from := f.dotted + "." + alias
	if from != to {
		f.reexports = append(f.reexports, [2]string{from, to})
	}
}
