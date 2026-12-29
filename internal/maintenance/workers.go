package maintenance

// drainingWorkers keep running while draining. They finish or record what
// was already started (audit records and Shared Signals, inboxes from the outbox, jobs timing
// out), or keep the cell restorable (backup cuts). Every other worker
// would start new work (a merge, an import, a delivery, a job), and waits.
// While read-only, every worker waits: their writes would be refused.
// Clone auditing writes to the signals database and isn't paused here; it
// stops only if that database can't be written.
var drainingWorkers = map[string]bool{
	"audit_anchor":         true,
	"audit_deliver":        true,
	"audit_prune":          true,
	"ssf_transmit":         true,
	"backup":               true,
	"notifications":        true,
	"actions_housekeeping": true,
	"maintenance_flush":    true,
}

// licenceWorkers keep running while only an expired licence keeps the cell
// read-only: the audit log's, Shared Signals' delivery, backup cuts, and the maintenance window's
// flush (both these lists have it: the database can be written). (Clone auditing isn't paused
// here at all, and an org export runs in its own request's goroutine.)
var licenceWorkers = map[string]bool{
	"audit_anchor":      true,
	"audit_deliver":     true,
	"audit_prune":       true,
	"ssf_transmit":      true,
	"backup":            true,
	"maintenance_flush": true,
}

// alwaysWorkers run in every mode: they don't write Hagane's databases.
// maintenance_gitdb turns gitdb's own read-only on and off with the window.
var alwaysWorkers = map[string]bool{"maintenance_gitdb": true}

// WorkerMay says whether the worker name (as metrics.Run knows it) may run
// a pass in state st.
func WorkerMay(name string, st State) bool {
	switch {
	case st.Mode == Off, alwaysWorkers[name]:
		return true
	case st.Mode == Draining:
		return drainingWorkers[name]
	case st.KeepDatabase && st.Source == FromLicence:
		return licenceWorkers[name]
	}
	return false
}
