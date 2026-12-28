package metrics

import "github.com/prometheus/client_golang/prometheus"

var (
	agentTaskBudgetEnded = prometheus.NewCounter(prometheus.CounterOpts{Namespace: ns, Name: "agent_task_budget_ended_total",
		Help: "Agent tasks a usage report took over their cap, or their agent's or org's monthly budget, and so ended."})
	agentTaskModelRefused = prometheus.NewCounter(prometheus.CounterOpts{Namespace: ns, Name: "agent_task_model_refused_total",
		Help: "Agent tasks a usage report ended for naming a model outside the task's allowlist."})
	agentTasksHeld = prometheus.NewGaugeVec(prometheus.GaugeOpts{Namespace: ns, Name: "agent_tasks_held",
		Help: "Agent tasks held, by reason: budget (a monthly budget is spent) or concurrency (too many active at once)."}, []string{"reason"})
)

func init() { Registry.MustRegister(agentTaskBudgetEnded, agentTaskModelRefused, agentTasksHeld) }

// AgentTaskBudgetEnded counts a task ended for its budget.
func AgentTaskBudgetEnded() { agentTaskBudgetEnded.Inc() }

// AgentTaskModelRefused counts a task ended for a model it may not use.
func AgentTaskModelRefused() { agentTaskModelRefused.Inc() }

// AgentTasksHeld sets how many tasks are held, by reason; a reason not
// given has none.
func AgentTasksHeld(by map[string]int64) {
	for _, r := range []string{"budget", "concurrency"} {
		agentTasksHeld.WithLabelValues(r).Set(float64(by[r]))
	}
}
