package store

import (
	"encoding/json"
	"fmt"
	"sort"

	"github.com/seqyuan/ennote/ennoworker/internal/agentflow"
	"github.com/seqyuan/ennote/ennoworker/internal/domain"
)

// FlowDefinitionInputs separates run inputs from runtime vars.
type FlowDefinitionInputs struct {
	Inputs map[string]any `json:"inputs,omitempty"`
	Vars   map[string]any `json:"vars,omitempty"`
}

// NormalizeFlowInputs builds the frozen inputs payload from user-supplied
// inputs and vars, validating input names and value types against the declared
// ports. A type mismatch fails the Run start before anything is frozen or
// dispatched, so a goal template can never resolve a wrongly-typed input.
func NormalizeFlowInputs(def *domain.FlowDefinition, inputs, vars map[string]any) (json.RawMessage, error) {
	normalized := FlowDefinitionInputs{Inputs: make(map[string]any), Vars: vars}
	unknown := make([]string, 0)
	for name, value := range inputs {
		if _, declared := def.Inputs[name]; !declared {
			unknown = append(unknown, name)
			continue
		}
		normalized.Inputs[name] = value
	}
	if len(unknown) > 0 {
		sort.Strings(unknown)
		return nil, fmt.Errorf("unknown flow inputs: %s", joinStrings(unknown, ", "))
	}
	names := make([]string, 0, len(normalized.Inputs))
	for name := range normalized.Inputs {
		names = append(names, name)
	}
	sort.Strings(names)
	mismatches := make([]string, 0)
	for _, name := range names {
		if reason := agentflow.PortValueMismatch(def.Inputs[name], normalized.Inputs[name]); reason != "" {
			mismatches = append(mismatches, fmt.Sprintf("input %q: %s", name, reason))
		}
	}
	if len(mismatches) > 0 {
		return nil, domain.NewCodedError(domain.ErrorInputTypeMismatch,
			fmt.Errorf("flow inputs do not match the declared ports: %s", joinStrings(mismatches, "; ")))
	}
	encoded, err := json.Marshal(normalized)
	if err != nil {
		return nil, err
	}
	return encoded, nil
}

func joinStrings(values []string, sep string) string {
	out := ""
	for i, v := range values {
		if i > 0 {
			out += sep
		}
		out += v
	}
	return out
}
