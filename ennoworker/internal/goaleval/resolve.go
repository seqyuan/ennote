package goaleval

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/seqyuan/ennote/ennoworker/internal/domain"
)

// ConfigRuntimeResolver resolves the management-plane model runtime from the
// settled Run's frozen effective config, reusing the compaction model profile
// override (the configured management-plane fast model). It falls back to the
// Run's initial runtime when no override was frozen. No project data-label gate
// is fabricated; a missing runtime fails closed rather than falling back to cloud.
type ConfigRuntimeResolver struct{}

func (ConfigRuntimeResolver) Resolve(_ context.Context, run *domain.AgentRun) (domain.ModelRuntimeSnapshot, error) {
	var eff domain.EffectiveRunConfig
	if err := json.Unmarshal(run.EffectiveConfig, &eff); err != nil {
		return domain.ModelRuntimeSnapshot{}, err
	}
	runtime := eff.CompactionRuntime
	if runtime.APIModel == "" {
		runtime = eff.InitialRuntime
	}
	if runtime.APIModel == "" {
		return domain.ModelRuntimeSnapshot{}, fmt.Errorf("no management-plane model runtime available")
	}
	return runtime, nil
}
