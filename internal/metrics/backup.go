package metrics

import (
	"time"

	"github.com/prometheus/client_golang/prometheus"
)

var (
	backupCuts = prometheus.NewCounterVec(prometheus.CounterOpts{Namespace: ns, Name: "backup_cuts_total",
		Help: "Cuts made (docs/design/backup-restore.md §1), by result: complete, or incomplete when a database couldn't name its point."}, []string{"result"})
	backupRestorableAge = prometheus.NewGauge(prometheus.GaugeOpts{Namespace: ns, Name: "backup_restorable_age_seconds",
		Help: "How far behind now a restore of every database could land: the RPO. -1 when one of them can't be restored at all (archiving off, nothing archived, or unreadable)."})
	backupCutAge = prometheus.NewGauge(prometheus.GaugeOpts{Namespace: ns, Name: "backup_cut_age_seconds",
		Help: "The age of the newest cut every database's WAL archive has; -1 when none inside the window has."})
	backupWALBehind = prometheus.NewGaugeVec(prometheus.GaugeOpts{Namespace: ns, Name: "backup_wal_behind_seconds",
		Help: "How much of a database's recent WAL isn't archived yet, as a time; -1 when nothing of it can be restored."}, []string{"database"})
	backupArchiving = prometheus.NewGaugeVec(prometheus.GaugeOpts{Namespace: ns, Name: "backup_archiving",
		Help: "1 when the database archives its WAL (archive_mode is on and its state could be read), 0 otherwise."}, []string{"database"})
	backupBaseAge = prometheus.NewGaugeVec(prometheus.GaugeOpts{Namespace: ns, Name: "backup_base_age_seconds",
		Help: "The age of the database's newest base backup, as its catalog lists it; -1 when it lists none or can't be read. Only databases with a catalog (HAGANE_BACKUP_BASE_*)."}, []string{"database"})
	backupBaseReach = prometheus.NewGaugeVec(prometheus.GaugeOpts{Namespace: ns, Name: "backup_base_reach_seconds",
		Help: "How far back the database's oldest base backup reaches: a restore can't land before it. -1 when there is none."}, []string{"database"})
	backupArchiveFailed = prometheus.NewGaugeVec(prometheus.GaugeOpts{Namespace: ns, Name: "backup_archive_failed",
		Help: "Failed attempts to archive the database's WAL, as pg_stat_archiver counts them (since its statistics were reset)."}, []string{"database"})
)

func init() {
	Registry.MustRegister(backupCuts, backupRestorableAge, backupCutAge, backupWALBehind, backupArchiving, backupArchiveFailed, backupBaseAge, backupBaseReach)
}

// BackupArchive is one database's archive, for Backup.
type BackupArchive struct {
	// Known is false when its state couldn't be read.
	Known, Archiving bool
	// Behind is -1 when nothing of it can be restored.
	Behind time.Duration
	Failed int64
	// BaseChecked is true when a catalog lists its base backups: then
	// BaseAge is the newest's age and BaseReach the oldest's, -1 for none.
	BaseChecked        bool
	BaseAge, BaseReach time.Duration
}

// BackupCut counts a cut.
func BackupCut(complete bool) {
	if complete {
		backupCuts.WithLabelValues("complete").Inc()
	} else {
		backupCuts.WithLabelValues("incomplete").Inc()
	}
}

// Backup sets the backup gauges: each database's archive, and the
// restorable and cut ages (-1 for none).
func Backup(by map[string]BackupArchive, restorableAge, cutAge time.Duration) {
	for n, a := range by {
		on := 0.0
		if a.Known && a.Archiving {
			on = 1
		}
		backupArchiving.WithLabelValues(n).Set(on)
		backupArchiveFailed.WithLabelValues(n).Set(float64(a.Failed))
		backupWALBehind.WithLabelValues(n).Set(seconds(a.Behind))
		if a.BaseChecked {
			backupBaseAge.WithLabelValues(n).Set(seconds(a.BaseAge))
			backupBaseReach.WithLabelValues(n).Set(seconds(a.BaseReach))
		}
	}
	backupRestorableAge.Set(seconds(restorableAge))
	backupCutAge.Set(seconds(cutAge))
}

func seconds(d time.Duration) float64 {
	if d < 0 {
		return -1
	}
	return d.Seconds()
}
