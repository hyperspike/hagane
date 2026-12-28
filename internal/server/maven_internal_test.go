package server

import (
	"sort"
	"strings"
	"testing"
)

func TestMavenVersionOrder(t *testing.T) {
	t.Parallel()
	want := []string{"1.0-alpha-1", "1.0-beta-2", "1.0-M1", "1.0-rc-1", "1.0-SNAPSHOT", "1", "1.0.1", "1.1", "1.9", "1.10", "2.0-SNAPSHOT", "2.0", "2.0-sp1"}
	got := append([]string(nil), want...)
	for i, j := 0, len(got)-1; i < j; i, j = i+1, j-1 {
		got[i], got[j] = got[j], got[i]
	}
	sort.SliceStable(got, func(i, j int) bool { return mavenCompare(got[i], got[j]) < 0 })
	if strings.Join(got, " ") != strings.Join(want, " ") {
		t.Fatalf("%v\nwant %v", got, want)
	}
}

func TestMavenPaths(t *testing.T) {
	t.Parallel()
	for path, want := range map[string]string{
		"com/acme/widgets/1.0/widgets-1.0.jar":                              "com.acme:widgets 1.0 widgets-1.0.jar  build=1.0 ext=jar",
		"com/acme/widgets/1.0/widgets-1.0-sources.jar.sha1":                 "com.acme:widgets 1.0 widgets-1.0-sources.jar sha1 build=1.0 ext=jar classifier=sources",
		"com/acme/widgets/1.0/widgets-1.0.pom.asc":                          "com.acme:widgets 1.0 widgets-1.0.pom.asc  build=1.0 ext=pom.asc",
		"com/acme/widgets/maven-metadata.xml":                               "com.acme:widgets  maven-metadata.xml ",
		"com/acme/widgets/maven-metadata.xml.md5":                           "com.acme:widgets  maven-metadata.xml md5",
		"com/acme/widgets/1.0-SNAPSHOT/maven-metadata.xml":                  "com.acme:widgets 1.0-SNAPSHOT maven-metadata.xml ",
		"com/acme/widgets/1.0-SNAPSHOT/widgets-1.0-20261227.101010-3.jar":   "com.acme:widgets 1.0-SNAPSHOT widgets-1.0-20261227.101010-3.jar  build=1.0-20261227.101010-3 ext=jar",
		"com/acme/widgets/1.0-SNAPSHOT/widgets-1.0-SNAPSHOT-tests.jar":      "com.acme:widgets 1.0-SNAPSHOT widgets-1.0-SNAPSHOT-tests.jar  build=1.0-SNAPSHOT ext=jar classifier=tests",
		"com/acme/widgets/1.0/widgets-1.0.1.jar":                            "com.acme:widgets 1.0 widgets-1.0.1.jar  not a file",
		"com/acme/widgets/1.0/gadgets-1.0.jar":                              "com.acme:widgets 1.0 gadgets-1.0.jar  not a file",
		"widgets/1.0/widgets-1.0.jar":                                       "bad",
		"com/a.b/widgets/1.0/widgets-1.0.jar":                               "bad",
	} {
		c, ok := parseMavenPath(strings.Split(path, "/"))
		got := "bad"
		if ok {
			got = c.name() + " " + c.version + " " + c.filename + " " + c.sum
			if !c.metadata() {
				if mf, ok := parseMavenFile(c); ok {
					got += " build=" + mf.build + " ext=" + mf.ext
					if mf.classifier != "" {
						got += " classifier=" + mf.classifier
					}
				} else {
					got += " not a file"
				}
			}
		}
		if got != want {
			t.Errorf("%s: %q, want %q", path, got, want)
		}
	}
}
