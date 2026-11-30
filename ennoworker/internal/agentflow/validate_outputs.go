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

// listItemsValid reports whether a list port's element declaration is one v1
// accepts: a scalar element, or an object element with a non-empty field schema
// whose fields are all scalars (no nested list/object). It is the gate the
// fan_out.over check shares with the generic port vocabulary check, so the two
// cannot disagree about what a list may expand over.
func listItemsValid(port domain.FlowPort) bool {
	if scalarPortType(port.Items) {
		return true
	}
	if port.Items != domain.PortTypeObject || len(port.ItemFields) == 0 {
		return false
	}
	for _, field := range port.ItemFields {
		if !scalarPortType(field.Type) {
			return false
		}
	}
	return true
}

// validateListItems emits the publish diagnostics for a list port's element
// declaration. Object elements are the extension point: they must declare their
// fields (item_fields_required) and every field must be a scalar
// (item_field_type_invalid), so {item.field} reads a field the contract pins.
func validateListItems(add func(ValidationDiagnostic), portField, name string, port domain.FlowPort) {
	if scalarPortType(port.Items) {
		return
	}
	if port.Items != domain.PortTypeObject {
		add(ValidationDiagnostic{Code: "output_type_invalid",
			Message: fmt.Sprintf("port %q is a list with items %q; elements are scalars (string, int, path, file, artifact) or object", name, port.Items),
			Field:   portField + ".items"})
		return
	}
	if len(port.ItemFields) == 0 {
		add(ValidationDiagnostic{Code: "item_fields_required",
			Message: fmt.Sprintf("port %q is a list of objects but declares no itemFields; an object element must declare its fields", name),
			Field:   portField + ".itemFields"})
		return
	}
	fields := make([]string, 0, len(port.ItemFields))
	for field := range port.ItemFields {
		fields = append(fields, field)
	}
	sort.Strings(fields)
	for _, field := range fields {
		if !scalarPortType(port.ItemFields[field].Type) {
			add(ValidationDiagnostic{Code: "item_field_type_invalid",
				Message: fmt.Sprintf("port %q itemFields %q is %q; object element fields must be scalars (string, int, path, file, artifact)", name, field, port.ItemFields[field].Type),
				Field:   portField + ".itemFields." + field})
		}
	}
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
			if len(port.ItemFields) > 0 && !(port.Type == domain.PortTypeList && port.Items == domain.PortTypeObject) {
				add(ValidationDiagnostic{Code: "output_type_invalid",
					Message: fmt.Sprintf("port %q declares itemFields but is not a list of objects; itemFields is only valid when items is object", name),
					Field:   portField + ".itemFields"})
			}
			if port.Type == domain.PortTypeList {
				validateListItems(add, portField, name, port)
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

// itemRefFirstField extracts the first field segment of an {item.field} goal
// reference path ("field.sub" -> "field"). Like outputRefFirstField it checks
// only the first segment and skips a numeric index, leaving deeper paths to
// runtime resolution. The path has no "output." prefix: {item.field} reads the
// element directly.
func itemRefFirstField(path string) (string, bool) {
	first, _, _ := strings.Cut(path, ".")
	if first == "" {
		return "", false
	}
	if _, err := strconv.Atoi(first); err == nil {
		return "", false
	}
	return first, true
}
