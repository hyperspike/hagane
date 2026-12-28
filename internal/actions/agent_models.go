package actions

import (
	"context"

	"github.com/hyperspike/hagane/internal/actions/jobparser"
	"github.com/hyperspike/hagane/internal/agentmodels"
)

// AllowedModelsEnv is the variable an agent task's jobs find their
// allowlist in (docs/design/agent-models.md): provider/model entries
// joined by commas, */* for every model, empty for none.
const AllowedModelsEnv = "HAGANE_ALLOWED_MODELS"

// agentTaskEnv is payload, a job of run, with the run's task's allowlist
// in its workflow-level env. Hagane's value wins over the workflow's own;
// a job's or step's env can still shadow it, which only misleads the job
// itself: the usage report and the gateway enforce the list.
func (s *Service) agentTaskEnv(ctx context.Context, run int64, payload []byte) ([]byte, error) {
	rows, err := s.q().AgentTaskRunModels(ctx, run)
	if err != nil || len(rows) == 0 {
		return payload, err
	}
	swf, err := jobparser.ReadSingle(payload)
	if err != nil {
		return nil, err
	}
	if swf.Env == nil {
		swf.Env = map[string]string{}
	}
	swf.Env[AllowedModelsEnv] = agentmodels.Env(allowlist(rows[0]))
	return swf.Marshal()
}
