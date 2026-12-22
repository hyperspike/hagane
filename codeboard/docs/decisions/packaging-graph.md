# Decision: packaging, build metadata and the graph between packages

Status: proposed, 2026-11-27. Nothing here is built except mdoc manual
pages (`internal/extract/mandoc`). It extends `package-manifests.md` and
uses its conventions throughout: dependency nodes, manifest nodes,
`imports` edges and scope attrs. The only additions are new ecosystems
and the manifests that declare them. Language manifests stay in
`package-manifests.md`; this record covers C-world build metadata and OS
packages.

## Problem

A C or C++ project, and many others, ship through layers that the graph
does not see today:

- **Build metadata:** Automake (`Makefile.am`) says which sources make
  which program or library, and which manual pages and headers are
  installed. Autoconf (`configure.ac`) and pkg-config (`.pc`) say what the
  project needs and what it provides.
- **Packaging:** an RPM spec, `debian/`, an Arch `PKGBUILD`, a Gentoo
  ebuild, an Alpine `APKBUILD`, or a macOS installer (`.pkg`) or disk
  image (`.dmg`) script splits that output into packages. Each package
  has dependencies, installed files and documentation.

Without these layers, `graph_affected` on `src/widget.c` stops at the C
code. It never reaches the `libwidget` package that ships the code, the
`widget(1)` page that documents it, or the downstream `.pc` and spec
files that depend on it.

## Model

### Manifest nodes

Each packaging file is a manifest in the sense of `package-manifests.md`.
It gets a node for each package it declares, in its own file, keyed
`<manifest>::<name>`, with `attrs.manifest`:

| Manifest | Node kind | Name |
| --- | --- | --- |
| `*.pc`, `*.pc.in` | `package` | the file's base name (the pkg-config module) |
| `configure.ac` | `project` | `AC_INIT`'s package name |
| `*.spec` | `package` | `Name`, and one per `%package` (`-n` or `name-sub`) |
| `debian/control` | `package` | each `Package` stanza; the `Source` stanza is a `project` |
| `PKGBUILD` | `package` | each `pkgname` entry (split packages) |
| `*.ebuild` | `package` | `category/name` from the path |
| `APKBUILD` | `package` | `pkgname` and each `subpackages` entry |
| `Distribution.xml`, `pkgbuild` invocations | `package` | the package identifier |

Automake programs and libraries are `target` nodes, as Make and CMake
targets are now. They are not manifests.

### Dependency nodes: new ecosystems

New ecosystems follow the existing key form, `extract.DependencyKey`, in
`.codeboard/dependencies`:

- **Distribution packages:** `dep:rpm:<name>`, `dep:deb:<name>`,
  `dep:arch:<name>`, `dep:gentoo:<category>/<name>`,
  `dep:alpine:<name>`, `dep:brew:<formula>` (Homebrew, which macOS
  packaging scripts install from).
- **Cross-distribution names** that the formats already spell:
  - `dep:pkgconfig:<module>`: RPM `pkgconfig(glib-2.0)`, Alpine
    `pc:glib-2.0`, `PKG_CHECK_MODULES`, CMake `pkg_check_modules`, Meson
    `dependency()`, a `.pc` file's `Requires`;
  - `dep:so:<soname>`: Alpine `so:libfoo.so.1`, RPM
    `libfoo.so.1()(64bit)`;
  - `dep:cmd:<name>`: Alpine `cmd:foo`, RPM `/usr/bin/foo` file
    dependencies.

  A distribution package's name differs between distributions
  (`libssl-dev`, `openssl-devel`, `dev-libs/openssl`, `openssl-dev`).
  These names are the same everywhere, so they are where packages from
  different distributions meet.

The attrs are those of `package-manifests.md`: `ecosystem`, `name`,
`declared`, `scope`, `direct`, `locked`, `checksums` and `registry`.
Packaging adds these scopes:

- `build`: `BuildRequires`, `Build-Depends`, `makedepends`, `DEPEND`/
  `BDEPEND`;
- `check`: `checkdepends`, Debian `<!nocheck>`, RPM `%check` needs;
- `optional`: `Recommends`, `Suggests`, `optdepends`, Gentoo
  USE-conditional atoms (`ssl? ( dev-libs/openssl )`), with the condition
  kept in `declared`.

`locked` stays empty: no packaging format commits a resolution. The
nearest thing, Debian's `.buildinfo`, is build output.

### Edges

- **Declared dependencies are `imports`** from the package node to the
  dependency node, extracted, at the declaring line, as in
  `package-manifests.md`.
- **Internal links instead of dependency nodes,** following the Go
  `require` and Cargo `path =` rules:
  - A dependency on a package the corpus declares imports that package's
    node, for example a spec's `Requires: %{name}-libs`, or a Debian
    `Depends: libwidget1 (= ${binary:Version})`.
  - A `pkgconfig(...)`/`pc:`/`PKG_CHECK_MODULES` dependency on a module
    whose `.pc` is in the corpus imports that `.pc` node.
  - `dep:cmd:<name>` resolves to the corpus `command` node or program
    target of that name. `dep:so:` resolves to the libtool library with
    that soname.
- **`installs`**, the one new edge kind, goes from a package node to the
  corpus files and targets it ships. Sources:
  - `%files`, with the standard path macros (`%{_mandir}`, `%{_bindir}`)
    expanded;
  - `debian/*.install` and `debian/*.manpages`;
  - `install` lines in `package()`;
  - an APKBUILD `-doc` subpackage;
  - Automake's `man_MANS`, `dist_man_MANS`, `include_HEADERS` and
    `pkgconfig_DATA`, from the Makefile.am's file node.

  `imports` would mean the package needs the file. `contains` is taken by
  a file's own nodes.
- **Building:** a spec's `%build`, a `build()` function and `debian/rules`
  run `./configure`, `make`, `meson`, `cmake` and `cargo`. These go
  through the existing `Command` refs, as Make recipes do now.
- **Other links:**
  - An ebuild's `inherit` `imports` its eclasses.
  - A `.pc.in` or `.spec.in` is the template of its output
    (`generatedfrom.go`).
  - Automake `SUBDIRS` `imports` each subdirectory's Makefile.am.

### Manual pages

Packages reach their documentation through `installs` edges to page
files. Between repositories, pages meet through a new ecosystem,
`dep:man:<name>(<section>)`:

- A page's file node carries `attrs.pages` (already built).
- A `.Xr` to a page the corpus does not have becomes `imports` (scope
  `optional`, `direct: false`) of `dep:man:ls(1)`.
- When the reference graph for the package holding that page is loaded,
  the dependency node resolves to the page.

Section 1, 6 and 8 pages already link to their program's `command` node,
so `dep:cmd:widget` in another repository's spec lands on the command,
its page and its code.

## Formats

| Format | Files | Parser | Notes |
| --- | --- | --- | --- |
| pkg-config | `*.pc`, `*.pc.in` | new, line-based (`internal/extract/manifest`) | `Name`, `Version`, `Requires(.private)` (`.private` is scope `build`), `Libs` (`-lfoo` to the library target), `Cflags` `-I` |
| Automake | `Makefile.am` | the Make extractor, plus Automake's primaries | `*_PROGRAMS`, `*_LTLIBRARIES` (with `-version-info` for the soname), `*_SOURCES` (target to its sources), install primaries above, `SUBDIRS` |
| Autoconf | `configure.ac`, `configure.in` | new, m4 macro calls only | `AC_INIT`, `PKG_CHECK_MODULES`, `AC_CHECK_LIB` (`dep:so:` by library name, inferred), `AC_CONFIG_FILES` (the `.in` templates), `AC_ARG_ENABLE`/`WITH` as options |
| RPM | `*.spec`, `*.spec.in` | new | `Name`, `%package`, `Requires`, `BuildRequires`, `Recommends`, `Provides` (aliases of the package node), `%files`, `%build`, `%check`; macros expanded from the file's own `%global` and `%define` and a fixed table of standard path macros; `%{?...}` conditionals left unexpanded |
| Debian | `debian/control`, `debian/*.install`, `*.manpages`, `*.links`, `debian/rules` | new (RFC 822 stanzas); `rules` through the Make extractor | `Build-Depends(-Arch,-Indep)`, `Depends`, `Pre-Depends`, `Recommends`, `Suggests`, `Provides`; alternatives (`a \| b`) are each `imports`; `${shlibs:Depends}` and other substvars add no edge |
| Arch | `PKGBUILD`, `.SRCINFO` | `.SRCINFO` (key = value) when present, else the Bash extractor's tree | `pkgname`, `depends`, `makedepends`, `checkdepends`, `optdepends`, `provides`, `package_*()` |
| Gentoo | `*.ebuild`, `metadata.xml`, `eclass/*.eclass` | Bash tree | `DEPEND`, `RDEPEND`, `BDEPEND`, `PDEPEND`, `IUSE`, `inherit`; atoms parsed for operator, version, slot and USE conditionals; the name without version is the key |
| Alpine | `APKBUILD` | Bash tree | `pkgname`, `subpackages`, `depends`, `makedepends`, `checkdepends`, `provides`; `so:`, `cmd:` and `pc:` map to the cross-distribution ecosystems |
| macOS `.pkg` | `Distribution.xml`, component plists, scripts running `pkgbuild` and `productbuild` | XML extractor; `Command` refs | identifier and version; `--root` and `--scripts` directories are `installs`; choices `imports` component packages |
| macOS `.dmg` | scripts running `hdiutil create` and `create-dmg`; `appdmg.json`; `dmgbuild` settings | `Command` refs; JSON extractor | a `package` node that `installs` the `.app` or `.pkg` it wraps; `brew install` lines are `dep:brew:` imports, scope `build` |

The built artifacts (`.rpm`, `.deb`, `.pkg.tar.zst`, `.apk`, `.pkg`,
`.dmg`) are not extracted. They are build output, usually ignored, and
binary. A repository that commits them gets a bare file node, as it does
now.

**".pkg" is ambiguous.** This record reads it as the macOS installer
package, with Arch's `.pkg.tar.*` covered by `PKGBUILD`. FreeBSD's `pkg`
(ports `Makefile`, `pkg-plist`, `pkg-descr`, `+MANIFEST`) and Solaris IPS
manifests would be further rows if they are wanted.

## Analytics

These follow `package-manifests.md` with no changes:

- Dependency nodes are left out of hubs, communities and cycles.
- Manifest nodes are listed only with `include_files`.
- `graph_affected` on a dependency follows `imports` in.

`installs` edges count as dependency edges for `graph_affected`, so a
change to a man page or header reaches the packages that ship it.

## Phases

1. **pkg-config, Autoconf and Automake.** These describe the project
   itself and pay off without any packaging. Example:
   `PKG_CHECK_MODULES` links the configure script to the `.pc` of a
   sibling library in the same monorepo. This phase also adds the
   `pkgconfig`, `so` and `cmd` ecosystems and the `installs` edge.
2. **RPM and Debian**, the two richest formats.
3. **ebuild, APKBUILD and PKGBUILD.** These share the Bash tree and an
   array-and-string variable reader.
4. **macOS `.pkg` and `.dmg`.** These are mostly `Command` refs over
   existing extractors.
5. **`dep:man:` and man(7) pages.** man(7) structure becomes worth
   extracting once packages install the pages. This includes go-md2man,
   ronn and pandoc output, which should be marked generated and linked to
   their Markdown source.

## Open questions

- **Aliases between distributions.** Should `dep:rpm:openssl-devel` and
  `dep:deb:libssl-dev` be linked to each other? One option is a curated
  alias table, like Repology's. The other is to leave them linked only
  through the `pkgconfig`, `so` and `cmd` names that both packages
  declare. This record proposes the second option until a real query
  needs more.
- **Reference graphs for distribution packages.** Distribution
  repositories are signed, so the reference worker could fetch source
  packages as it fetches Go modules (`reference-graphs.md`), with the
  same public/private rule. `registry` would then be set from the
  repository a package comes from.
- **Version ranges.** A `BuildRequires: foo >= 2` that the in-repo
  `foo.pc` (version 1.9) no longer satisfies would be a finding
  (`code-graph-findings.md`), not an edge.
