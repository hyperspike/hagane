package main

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"github.com/hyperspike/hagane/internal/backup"
)

func TestBackupConfig(t *testing.T) {
	for _, c := range []struct {
		every, window string
		i, w          time.Duration
		bad           bool
	}{
		{"", "", time.Hour, 14 * 24 * time.Hour, false},
		{"off", "30d", 0, 30 * 24 * time.Hour, false},
		{"15m", "336h", 15 * time.Minute, 336 * time.Hour, false},
		{"10s", "", 0, 0, true},
		{"", "30m", 0, 0, true},
		{"soon", "", 0, 0, true},
	} {
		t.Setenv("HAGANE_BACKUP_CUT_INTERVAL", c.every)
		t.Setenv("HAGANE_BACKUP_WINDOW", c.window)
		i, w, err := backupConfig()
		if (err != nil) != c.bad || !c.bad && (i != c.i || w != c.w) {
			t.Errorf("%q %q: %v %v %v", c.every, c.window, i, w, err)
		}
	}
}

func TestPrintBackupStatus(t *testing.T) {
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	since := now.Add(-50 * time.Minute)
	st := backup.Status{
		Archives: map[string]backup.Archive{
			"hagane": {Archiving: true, LastWAL: "000000010000000000000009", LastAt: now.Add(-time.Minute), CurrentWAL: "00000001000000000000000A", Now: now},
			"gitdb":  {Archiving: false, Now: now},
		},
		Cuts: []backup.Cut{
			{Name: "hagane-20261226T110000Z", Complete: true, Points: map[string]backup.Point{
				"hagane": {WALFile: "000000010000000000000009"}, "gitdb": {WALFile: "000000010000000000000004"}}},
			{Name: "hagane-20261226T100000Z", Complete: true, Restorable: &since, Points: map[string]backup.Point{
				"hagane": {WALFile: "000000010000000000000008"}, "gitdb": {Error: "unavailable"}}},
		},
	}
	var out bytes.Buffer
	printBackupStatus(&out, st, []string{"gitdb", "hagane"}, now)
	s := out.String()
	for _, want := range []string{
		"gitdb     off", "nothing restorable", "hagane    on         000000010000000000000009", "1m0s",
		"Not every database can be restored",
		"hagane-20261226T110000Z  true      no", "gitdb: 000000010000000000000004 not archived",
		"since 2026-12-26T11:10:00Z", "gitdb: unavailable",
	} {
		if !strings.Contains(s, want) {
			t.Errorf("no %q in\n%s", want, s)
		}
	}
}
