package server

import (
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// TestActivityTypes: activityTypes and hagane_activity_type (the baseline
// migration) name the same event types, so the feed's indexes cover every
// type it reads.
func TestActivityTypes(t *testing.T) {
	t.Parallel()
	b, err := os.ReadFile("../store/migrations/00001_baseline.sql")
	if err != nil {
		t.Fatal(err)
	}
	src := string(b)
	start := strings.Index(src, "CREATE FUNCTION public.hagane_activity_type(")
	end := strings.Index(src[start:], "$$;")
	if start < 0 || end < 0 {
		t.Fatal("hagane_activity_type not found")
	}
	var sql []string
	for _, m := range regexp.MustCompile(`'([a-z_]+\.[a-z_]+)'`).FindAllStringSubmatch(src[start:start+end], -1) {
		sql = append(sql, m[1])
	}
	var goTypes []string
	for _, ts := range activityTypes {
		goTypes = append(goTypes, ts...)
	}
	slices.Sort(sql)
	slices.Sort(goTypes)
	if !slices.Equal(sql, goTypes) {
		t.Fatalf("hagane_activity_type has %v,\nactivityTypes %v", sql, goTypes)
	}
}
