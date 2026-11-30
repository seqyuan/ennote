package agentflow

// Outputs data-contract validation: the port type vocabulary, where a task may
// declare outputs, and the first-segment check on consumer goal references.
// Split out of validate.go so the generic publish checks and this vocabulary
// stay separately readable.

import (
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/seqyuan/ennote/ennoworker/internal/domain"
)

// knownPortType is the v1 port vocabulary. One implementation covers every
// declared port (flow inputs, flow outputs, task outputs): a type that is not
// in this list is an authoring error wherever it appears, and freeze compares
// input values against these types, so a misspelling must not reach freeze.
func knownPortType(portType string) bool {
	switch portType {
	case domain.PortTypeString, domain.PortTypeInt, domain.PortTypePath,
		domain.PortTypeFile, domain.PortTypeArtifact, domain.PortTypeList:
		return true
	}
	return false
}

// validateOutputDeclarations validates the outputs data contract at publish:
// every declared port uses a known type, and outputs only hang on tasks whose
// payload the fold can actually check.
func validateOutputDeclarations(add func(ValidationDiagnostic), def *domain.FlowDefinition) {
	checkPorts := func(field string, ports map[string]domain.FlowPort) {
		names := make([]string, 0, len(ports))
		for name := range ports {
			names = append(names, name)
		}
		sort.Strings(names)
		for _, name := range names {
			port := ports[name]
			portField := field + "." + name
			if !knownPortType(port.Type) {
				add(ValidationDiagnostic{Code: "output_type_invalid",
					Message: fmt.Sprintf("port %q declares unknown type %q (supported: string, int, path, file, artifact, list)", name, port.Type),
					Field:   portField + ".type"})
			}
			if port.Items != "" && port.Type != domain.PortTypeList {
				add(ValidationDiagnostic{Code: "output_type_invalid",
					Message: fmt.Sprintf("port %q declares items %q but is %q; items is only valid on a list port", name, port.Items, port.Type),
					Field:   portField + ".items"})
			}
			if port.Type == domain.PortTypeList && !scalarPortType(port.Items) {
				add(ValidationDiagnostic{Code: "output_type_invalid",
					Message: fmt.Sprintf("port %q is a list with items %q; v1 list elements are scalars (string, int, path, file, artifact)", name, port.Items),
					Field:   portField + ".items"})
			}
		}
	}
	checkPorts("inputs", def.Inputs)
	checkPorts("outputs", def.Outputs)

	names := make([]string, 0, len(def.Tasks))
	for name := range def.Tasks {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		task := def.Tasks[name]
		if len(task.Outputs) == 0 {
			continue
		}
		field := "tasks." + name
		// A check gate's payload is the framework's fixed shape and a terminal
		// is never dispatched, so neither has a payload the fold could check
		// against a declared schema. Same shape as acceptance_not_supported.
		switch {
		case task.Terminal != nil:
			add(ValidationDiagnostic{Code: "outputs_not_supported",
				Message: fmt.Sprintf("task %q is a terminal task and cannot declare outputs", name),
				Field:   field + ".outputs"})
			continue
		case task.Type == domain.FlowTaskCheck:
			add(ValidationDiagnostic{Code: "outputs_not_supported",
				Message: fmt.Sprintf("task %q is a check task and cannot declare outputs", name),
				Field:   field + ".outputs"})
			continue
		}
		checkPorts(field+".outputs", task.Outputs)
	}
}

// outputRefFirstField extracts the first field segment of a task-output goal
// reference path ("output.field.sub" -> "field"). It reports false when there
// is nothing to check: the whole payload ("output" or no path), a numeric
// first segment (an array index into a fan_out aggregate, not a field name),
// or a path outside the output. vocabulary (which keeps its historical
// runtime-resolved behavior).
func outputRefFirstField(path string) (string, bool) {
	if !strings.HasPrefix(path, "output.") {
		return "", false
	}
	rest := strings.TrimPrefix(path, "output.")
	first, _, _ := strings.Cut(rest, ".")
	if first == "" {
		return "", false
	}
	if _, err := strconv.Atoi(first); err == nil {
		return "", false
	}
	return first, true
}
