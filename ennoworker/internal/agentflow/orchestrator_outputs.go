package agentflow

// Flow output binding: which task's output fills a declared port. Kept apart from
// the dispatch loop because provenance is its own concern, and because both flow
// exits must resolve a port the same way.

import (
	"encoding/json"
	"fmt"

	"github.com/seqyuan/ennote/ennoworker/internal/domain"
)

// bindFlowOutput resolves one declared port through the terminal the flow ended
// with (nil for the all-completed exit). Both exits share domain.FlowOutputProducer,
// so a port's provenance no longer depends on which way the flow ended: the terminal
// exit used to fall back to the terminal's first dependency and the all-completed
// exit to the alphabetically-last completed task, which could bind one port two ways.
//
// produced is false when the producer legitimately submitted nothing — an optional
// task that failed, or a branch that never ran. The port is then OMITTED, not filled
// from another task and not fatal: `optional` exists so a flow can complete without
// that task, and a missing output is honest where a substituted one is not.
func bindFlowOutput(def domain.FlowDefinition, name string, terminal *domain.FlowTask,
	taskOutputs map[string]json.RawMessage) (json.RawMessage, bool, error) {
	producer, ok := domain.FlowOutputProducer(def, name, terminal)
	if !ok {
		return nil, false, fmt.Errorf("flow output %q has no declared producing task", name)
	}
	payload, produced := taskOutputs[producer]
	return payload, produced, nil
}

// resolveFlowOutputs binds the port the terminal task declares. Only that port:
// a branch flow reaches its terminal while the unselected branch stays pending, so
// the other declared ports legitimately have no producer output on this path.
func resolveFlowOutputs(def domain.FlowDefinition, terminal domain.FlowTask,
	taskOutputs map[string]json.RawMessage) (map[string]json.RawMessage, error) {
	outputs := map[string]json.RawMessage{}
	if terminal.Terminal == nil || terminal.Terminal.Output == "" {
		return outputs, nil
	}
	name := terminal.Terminal.Output
	payload, produced, err := bindFlowOutput(def, name, &terminal, taskOutputs)
	if err != nil {
		return nil, err
	}
	if produced {
		outputs[name] = payload
	}
	return outputs, nil
}

// resolveFlowOutputsAll binds every declared port whose producer submitted an
// output. This exit is reached when every task completed, but an optional task may
// have completed as failed, so a port can still be legitimately absent.
func resolveFlowOutputsAll(def domain.FlowDefinition, taskOutputs map[string]json.RawMessage) (map[string]json.RawMessage, error) {
	outputs := make(map[string]json.RawMessage, len(def.Outputs))
	for name := range def.Outputs {
		payload, produced, err := bindFlowOutput(def, name, nil, taskOutputs)
		if err != nil {
			return nil, err
		}
		if produced {
			outputs[name] = payload
		}
	}
	return outputs, nil
}
