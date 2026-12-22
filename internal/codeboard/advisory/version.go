// Package advisory reads OSV vulnerability advisories and decides which
// dependency versions they affect (docs/decisions/dependency-advisories.md).
// Versions are compared the way each ecosystem orders them; a version that
// does not parse is reported as such, never guessed.
package advisory

import (
	"math/big"
	"regexp"
	"strconv"
	"strings"

	"golang.org/x/mod/semver"
)

// Ecosystems, as dependency keys name them (extract.Eco*).
const (
	EcoGo    = "go"
	EcoCargo = "cargo"
	EcoNPM   = "npm"
	EcoPyPI  = "pypi"
	EcoMaven = "maven"
	EcoNuGet = "nuget"
)

// osvEcosystems maps OSV's ecosystem names to ours.
var osvEcosystems = map[string]string{"Go": EcoGo, "crates.io": EcoCargo, "npm": EcoNPM, "PyPI": EcoPyPI,
	"Maven": EcoMaven, "NuGet": EcoNuGet}

// OSVEcosystem is OSV's name for one of ours ("crates.io" for cargo), as
// its bulk downloads are named.
func OSVEcosystem(eco string) string {
	for k, v := range osvEcosystems {
		if v == eco {
			return k
		}
	}
	return ""
}

// Ecosystems lists ours, in a fixed order.
func Ecosystems() []string { return []string{EcoGo, EcoCargo, EcoNPM, EcoPyPI, EcoMaven, EcoNuGet} }

// Compare orders two versions of ecosystem eco: -1, 0 or 1, and ok false
// when either does not parse.
func Compare(eco, a, b string) (int, bool) {
	switch eco {
	case EcoGo, EcoCargo, EcoNPM:
		va, vb := semverOf(a), semverOf(b)
		if !semver.IsValid(va) || !semver.IsValid(vb) {
			return 0, false
		}
		return semver.Compare(va, vb), true
	case EcoPyPI:
		pa, oka := parsePEP440(a)
		pb, okb := parsePEP440(b)
		if !oka || !okb {
			return 0, false
		}
		return pa.compare(pb), true
	case EcoMaven:
		if strings.TrimSpace(a) == "" || strings.TrimSpace(b) == "" {
			return 0, false
		}
		return compareMaven(a, b), true
	case EcoNuGet:
		na, oka := parseNuGet(a)
		nb, okb := parseNuGet(b)
		if !oka || !okb {
			return 0, false
		}
		return na.compare(nb), true
	}
	return 0, false
}

// semverOf is v with Go's "v" prefix, and Go's +incompatible dropped (it
// is build metadata, which semver ignores anyway).
func semverOf(v string) string {
	v = strings.TrimSpace(v)
	if !strings.HasPrefix(v, "v") {
		v = "v" + v
	}
	return v
}

// --- PEP 440 ---------------------------------------------------------------

var pep440 = regexp.MustCompile(`(?i)^v?(?:(\d+)!)?(\d+(?:\.\d+)*)(?:[-_.]?(a|alpha|b|beta|c|rc|pre|preview)[-_.]?(\d*))?` +
	`(?:-(\d+)|[-_.]?(post|rev|r)[-_.]?(\d*))?(?:[-_.]?(dev)[-_.]?(\d*))?(?:\+([a-z0-9]+(?:[-_.][a-z0-9]+)*))?$`)

type pyVersion struct {
	epoch   int64
	release []int64
	// pre: kind 0 a, 1 b, 2 rc; hasPre false sorts after any pre.
	hasPre  bool
	preKind int
	pre     int64
	hasPost bool
	post    int64
	hasDev  bool
	dev     int64
	local   string
}

func atoi(s string) int64 {
	n, _ := strconv.ParseInt(s, 10, 64)
	return n
}

func parsePEP440(s string) (pyVersion, bool) {
	m := pep440.FindStringSubmatch(strings.TrimSpace(s))
	if m == nil {
		return pyVersion{}, false
	}
	var v pyVersion
	v.epoch = atoi(m[1])
	for _, p := range strings.Split(m[2], ".") {
		v.release = append(v.release, atoi(p))
	}
	if m[3] != "" {
		v.hasPre = true
		switch strings.ToLower(m[3]) {
		case "a", "alpha":
			v.preKind = 0
		case "b", "beta":
			v.preKind = 1
		default:
			v.preKind = 2
		}
		v.pre = atoi(m[4])
	}
	if m[5] != "" {
		v.hasPost, v.post = true, atoi(m[5])
	} else if m[6] != "" {
		v.hasPost, v.post = true, atoi(m[7])
	}
	if m[8] != "" {
		v.hasDev, v.dev = true, atoi(m[9])
	}
	v.local = strings.ToLower(m[10])
	return v, true
}

func cmpInt(a, b int64) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}

func (a pyVersion) compare(b pyVersion) int {
	if c := cmpInt(a.epoch, b.epoch); c != 0 {
		return c
	}
	for i := 0; i < max(len(a.release), len(b.release)); i++ {
		var x, y int64
		if i < len(a.release) {
			x = a.release[i]
		}
		if i < len(b.release) {
			y = b.release[i]
		}
		if c := cmpInt(x, y); c != 0 {
			return c
		}
	}
	// A dev release with no pre or post sorts before the pre-releases.
	key := func(v pyVersion) (int64, int64, int64) {
		switch {
		case !v.hasPre && !v.hasPost && v.hasDev:
			return -1, 0, 0
		case v.hasPre:
			return int64(v.preKind), v.pre, 0
		}
		return 3, 0, 0 // final
	}
	ak, an, _ := key(a)
	bk, bn, _ := key(b)
	if c := cmpInt(ak, bk); c != 0 {
		return c
	}
	if c := cmpInt(an, bn); c != 0 {
		return c
	}
	post := func(v pyVersion) int64 {
		if v.hasPost {
			return v.post
		}
		return -1
	}
	if c := cmpInt(post(a), post(b)); c != 0 {
		return c
	}
	dev := func(v pyVersion) (int64, int64) {
		if v.hasDev {
			return 0, v.dev
		}
		return 1, 0
	}
	ad, adn := dev(a)
	bd, bdn := dev(b)
	if c := cmpInt(ad, bd); c != 0 {
		return c
	}
	if c := cmpInt(adn, bdn); c != 0 {
		return c
	}
	return strings.Compare(a.local, b.local)
}

// --- Maven ComparableVersion ------------------------------------------------
//
// A port of org.apache.maven.artifact.versioning.ComparableVersion: a
// version is a list of numbers and qualifiers, "-" and transitions
// between digits and letters starting sub-lists, trailing "null" items
// (0, "", an empty list) dropped.

const (
	mInt = iota
	mStr
	mList
)

type mItem struct {
	kind int
	num  *big.Int
	str  string // a comparable qualifier, after aliases
	list []*mItem
}

// mavenQualifiers is Maven's order; unknown qualifiers sort after them.
var mavenQualifiers = []string{"alpha", "beta", "milestone", "rc", "snapshot", "", "sp"}

func comparableQualifier(q string) string {
	for i, k := range mavenQualifiers {
		if k == q {
			return strconv.Itoa(i)
		}
	}
	return strconv.Itoa(len(mavenQualifiers)) + "-" + q
}

func newMavenString(s string, followedByDigit bool) *mItem {
	if followedByDigit && len(s) == 1 {
		switch s {
		case "a":
			s = "alpha"
		case "b":
			s = "beta"
		case "m":
			s = "milestone"
		}
	}
	switch s {
	case "ga", "final", "release":
		s = ""
	case "cr":
		s = "rc"
	}
	return &mItem{kind: mStr, str: s}
}

func newMavenItem(digit bool, s string) *mItem {
	if digit {
		n, _ := new(big.Int).SetString(s, 10)
		return &mItem{kind: mInt, num: n}
	}
	return newMavenString(s, false)
}

func (it *mItem) isNull() bool {
	switch it.kind {
	case mInt:
		return it.num.Sign() == 0
	case mStr:
		return it.str == ""
	}
	return len(it.list) == 0
}

func (it *mItem) normalize() {
	for i := len(it.list) - 1; i >= 0; i-- {
		last := it.list[i]
		if last.isNull() {
			it.list = append(it.list[:i], it.list[i+1:]...)
		} else if last.kind != mList {
			break
		}
	}
}

func parseMaven(v string) *mItem {
	v = strings.ToLower(strings.TrimSpace(v))
	root := &mItem{kind: mList}
	list := root
	stack := []*mItem{root}
	sub := func() {
		nl := &mItem{kind: mList}
		list.list = append(list.list, nl)
		list = nl
		stack = append(stack, nl)
	}
	digit, start := false, 0
	for i := 0; i < len(v); i++ {
		c := v[i]
		switch {
		case c == '.' || c == '-':
			if i == start {
				list.list = append(list.list, &mItem{kind: mInt, num: big.NewInt(0)})
			} else {
				list.list = append(list.list, newMavenItem(digit, v[start:i]))
			}
			start = i + 1
			if c == '-' {
				sub()
			}
		case c >= '0' && c <= '9':
			if !digit && i > start {
				list.list = append(list.list, newMavenString(v[start:i], true))
				start = i
				sub()
			}
			digit = true
		default:
			if digit && i > start {
				list.list = append(list.list, newMavenItem(true, v[start:i]))
				start = i
				sub()
			}
			digit = false
		}
	}
	if len(v) > start {
		list.list = append(list.list, newMavenItem(digit, v[start:]))
	}
	for i := len(stack) - 1; i >= 0; i-- {
		stack[i].normalize()
	}
	return root
}

// cmpMaven compares a with b, where b nil is the absent item.
func cmpMaven(a, b *mItem) int {
	switch a.kind {
	case mInt:
		if b == nil {
			if a.num.Sign() == 0 {
				return 0
			}
			return 1
		}
		if b.kind == mInt {
			return a.num.Cmp(b.num)
		}
		return 1
	case mStr:
		if b == nil {
			return strings.Compare(comparableQualifier(a.str), comparableQualifier(""))
		}
		switch b.kind {
		case mInt, mList:
			return -1
		}
		return strings.Compare(comparableQualifier(a.str), comparableQualifier(b.str))
	}
	if b == nil {
		if len(a.list) == 0 {
			return 0
		}
		return cmpMaven(a.list[0], nil)
	}
	switch b.kind {
	case mInt:
		return -1
	case mStr:
		return 1
	}
	for i := 0; i < max(len(a.list), len(b.list)); i++ {
		var l, r *mItem
		if i < len(a.list) {
			l = a.list[i]
		}
		if i < len(b.list) {
			r = b.list[i]
		}
		var c int
		switch {
		case l == nil && r == nil:
		case l == nil:
			c = -cmpMaven(r, nil)
		default:
			c = cmpMaven(l, r)
		}
		if c != 0 {
			return c
		}
	}
	return 0
}

func compareMaven(a, b string) int { return cmpMaven(parseMaven(a), parseMaven(b)) }

// --- NuGet -------------------------------------------------------------------

type nugetVersion struct {
	parts [4]int64
	pre   []string
}

var nugetRe = regexp.MustCompile(`^v?(\d+)(?:\.(\d+))?(?:\.(\d+))?(?:\.(\d+))?(?:-([0-9A-Za-z.-]+))?(?:\+[0-9A-Za-z.-]+)?$`)

func parseNuGet(s string) (nugetVersion, bool) {
	m := nugetRe.FindStringSubmatch(strings.TrimSpace(s))
	if m == nil {
		return nugetVersion{}, false
	}
	var v nugetVersion
	for i := range 4 {
		v.parts[i] = atoi(m[i+1])
	}
	if m[5] != "" {
		v.pre = strings.Split(strings.ToLower(m[5]), ".")
	}
	return v, true
}

func (a nugetVersion) compare(b nugetVersion) int {
	for i := range 4 {
		if c := cmpInt(a.parts[i], b.parts[i]); c != 0 {
			return c
		}
	}
	switch {
	case len(a.pre) == 0 && len(b.pre) == 0:
		return 0
	case len(a.pre) == 0:
		return 1
	case len(b.pre) == 0:
		return -1
	}
	for i := 0; i < max(len(a.pre), len(b.pre)); i++ {
		if i >= len(a.pre) {
			return -1
		}
		if i >= len(b.pre) {
			return 1
		}
		x, y := a.pre[i], b.pre[i]
		nx, ex := strconv.ParseInt(x, 10, 64)
		ny, ey := strconv.ParseInt(y, 10, 64)
		switch {
		case ex == nil && ey == nil:
			if c := cmpInt(nx, ny); c != 0 {
				return c
			}
		case ex == nil:
			return -1
		case ey == nil:
			return 1
		default:
			if c := strings.Compare(x, y); c != 0 {
				return c
			}
		}
	}
	return 0
}
