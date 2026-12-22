package manifest

import (
	"bufio"
	"bytes"
	"io/fs"
	"path"
	"strings"

	"github.com/hyperspike/hagane/internal/codeboard/extract"
)

// isGradleLock reports whether rel is a Gradle dependency lockfile:
// gradle.lockfile (and the buildscript- and settings- ones) beside a
// build script, or a per-configuration file under gradle/dependency-locks
// in the format before Gradle 6.4.
func isGradleLock(rel string) bool {
	switch base := path.Base(rel); {
	case base == "gradle.lockfile" || base == "buildscript-gradle.lockfile" || base == "settings-gradle.lockfile":
		return true
	case strings.HasSuffix(base, ".lockfile"):
		return path.Base(path.Dir(rel)) == "dependency-locks" && path.Base(path.Dir(path.Dir(rel))) == "gradle"
	}
	return false
}

// gradleLock reads a Gradle lockfile: one group:name:version per line,
// followed by =configurations in the current format. The resolved
// versions are locked; Gradle records no checksums or edges there.
func (s *state) gradleLock(rel string) {
	b, err := fs.ReadFile(s.fsys, rel)
	if err != nil {
		return
	}
	sc := bufio.NewScanner(bytes.NewReader(b))
	sc.Buffer(make([]byte, 0, 4096), 1<<20)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || line[0] == '#' {
			continue
		}
		coords, _, _ := strings.Cut(line, "=")
		if coords == "empty" {
			continue
		}
		parts := strings.Split(coords, ":")
		if len(parts) != 3 || parts[0] == "" || parts[1] == "" || parts[2] == "" {
			continue
		}
		s.locked(extract.Dependency{Ecosystem: extract.EcoMaven, Name: parts[0] + ":" + parts[1], Manifest: rel, Locked: parts[2]})
	}
}
