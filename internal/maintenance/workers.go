package maintenance

// drainingWorkers keep running while draining. They finish or record what
// was already started (audit records, inboxes from the outbox, jobs timing
// out), or keep the cell restorable (backup cuts). Every other worker
// would start new work (a merge, an import, a delivery, a job), and waits.
// While read-only, every worker waits: their writes would be refused.
// Clone auditing writes to the signals database and isn't paused here; it
// stops only if that database can't be written.
var drainingWorkers = map[string]bool{
	"audit_anchor":         true,
	"audit_deliver":        true,
	"audit_prune":          true,
	"backup":               true,
	"notifications":        true,
	"actions_housekeeping": true,
}

// WorkerMay says whether the worker name (as metrics.Run knows it) may run
// a pass in mode m.
func WorkerMay(name string, m Mode) bool {
	switch m {
	case Off:
		return true
	case Draining:
		return drainingWorkers[name]
	}
	return false
}
