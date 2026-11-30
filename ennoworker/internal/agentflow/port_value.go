package agentflow

// Runtime port-value matching, shared by Run freeze (input validation) and
// fold (output schema validation) so the two can never disagree about what a
// declared port accepts.

import (
	"fmt"
	"math"
	"sort"

	"github.com/seqyuan/ennote/ennoworker/internal/domain"
)

// PortValueMismatch reports why value does not satisfy port, or "" when it
// does. Values are JSON-decoded payload shapes: string, float64, []any,
// map[string]any, bool, nil. bool and null match no v1 port type. An empty
// port type means string, mirroring normalizePort.
func PortValueMismatch(port domain.FlowPort, value any) string {
	portType := port.Type
	if portType == "" {
		portType = domain.PortTypeString
	}
	switch portType {
	case domain.PortTypeString, domain.PortTypePath, domain.PortTypeFile, domain.PortTypeArtifact:
		if _, ok := value.(string); ok {
			return ""
		}
	case domain.PortTypeInt:
		if integerPortValue(value) {
			return ""
		}
	case domain.PortTypeList:
		items, ok := value.([]any)
		if !ok {
			break
		}
		element := domain.FlowPort{Type: port.Items, ItemFields: port.ItemFields}
		for i, item := range items {
			if reason := PortValueMismatch(element, item); reason != "" {
				return fmt.Sprintf("element %d: %s", i, reason)
			}
		}
		return ""
	case domain.PortTypeObject:
		object, ok := value.(map[string]any)
		if !ok {
			break
		}
		// A floor, like task outputs: every declared field must exist and match,
		// while extra fields the element carries are allowed.
		names := make([]string, 0, len(port.ItemFields))
		for name := range port.ItemFields {
			names = append(names, name)
		}
		sort.Strings(names)
		for _, name := range names {
			fieldValue, present := object[name]
			if !present {
				return fmt.Sprintf("missing field %q", name)
			}
			if reason := PortValueMismatch(port.ItemFields[name], fieldValue); reason != "" {
				return fmt.Sprintf("field %q: %s", name, reason)
			}
		}
		return ""
	default:
		return fmt.Sprintf("unsupported port type %q", portType)
	}
	return fmt.Sprintf("expected %s, got %s", portType, portValueKind(value))
}

// integerPortValue accepts a JSON number only when it is a whole number.
// encoding/json decodes every number as float64, so 3 arrives as 3.0; a
// fractional value is a mismatch, not a truncation.
func integerPortValue(value any) bool {
	switch v := value.(type) {
	case int:
		return true
	case int64:
		return true
	case float64:
		return !math.IsInf(v, 0) && !math.IsNaN(v) && math.Trunc(v) == v
	}
	return false
}

func portValueKind(value any) string {
	switch value.(type) {
	case nil:
		return "null"
	case bool:
		return "boolean"
	case string:
		return "string"
	case float64, int, int64:
		return "number"
	case []any:
		return "array"
	case map[string]any:
		return "object"
	}
	return fmt.Sprintf("%T", value)
}
