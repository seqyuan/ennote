package agentflow

import (
	"encoding/json"
	"fmt"
	"strings"
)

// ResolveGoalTemplate fills {inputs.x}, {task.X.output(.field)}, {flow.vars.y}
// from the frozen run inputs/vars and the completed task checkpoints.
func ResolveGoalTemplate(template string, inputs, vars map[string]any, taskOutputs map[string]json.RawMessage) (string, error) {
	var builder strings.Builder
	last := 0
	for _, match := range goalRefPattern.FindAllStringSubmatchIndex(template, -1) {
		start, end := match[0], match[1]
		builder.WriteString(template[last:start])
		raw := template[start+1 : end-1]
		value, err := resolveRef(raw, inputs, vars, taskOutputs)
		if err != nil {
			return "", err
		}
		builder.WriteString(value)
		last = end
	}
	builder.WriteString(template[last:])
	return builder.String(), nil
}

func resolveRef(raw string, inputs, vars map[string]any, taskOutputs map[string]json.RawMessage) (string, error) {
	switch {
	case strings.HasPrefix(raw, "inputs."):
		name := strings.TrimPrefix(raw, "inputs.")
		value, ok := lookupPath(inputs, name)
		if !ok {
			return "", fmt.Errorf("input %q is not available", name)
		}
		return stringifyValue(value), nil
	case strings.HasPrefix(raw, "task."):
		rest := strings.TrimPrefix(raw, "task.")
		task, path, hasPath := strings.Cut(rest, ".")
		payload, ok := taskOutputs[task]
		if !ok {
			// Typed, so the caller can ask WHICH task has no output instead of
			// matching on a message: a producer that failed while optional is a
			// named diagnosis, not a generic resolution error.
			return "", &missingTaskOutputError{task: task}
		}
		if !hasPath || strings.TrimPrefix(path, "output") == "" {
			return string(payload), nil
		}
		field := strings.TrimPrefix(path, "output.")
		if field == "" {
			return string(payload), nil
		}
		var root any
		if err := json.Unmarshal(payload, &root); err != nil {
			return "", fmt.Errorf("task %q output is not valid JSON; cannot read field %q", task, field)
		}
		value, ok := lookupPath(root, field)
		if !ok {
			return "", fmt.Errorf("task %q output has no field %q", task, field)
		}
		return stringifyValue(value), nil
	case raw == "item", strings.HasPrefix(raw, "item."):
		// Left intact: a fan_out task binds {item} and {item.field} per instance
		// after this resolution, and the node's recorded goal is the template,
		// not one instance's goal.
		return "{" + raw + "}", nil
	case strings.HasPrefix(raw, "flow.vars."):
		name := strings.TrimPrefix(raw, "flow.vars.")
		value, ok := lookupPath(vars, name)
		if !ok {
			return "", fmt.Errorf("flow var %q is not set", name)
		}
		return stringifyValue(value), nil
	default:
		return "", fmt.Errorf("unsupported goal reference {%s}", raw)
	}
}

// missingTaskOutputError reports a goal reference to a task that has no recorded
// output. Its message is the historical one (the status is what an author needs
// to hear); the type is what lets the orchestrator name an optional producer.
type missingTaskOutputError struct{ task string }

func (e *missingTaskOutputError) Error() string {
	return fmt.Sprintf("task %q output is not available (dependency not completed)", e.task)
}
