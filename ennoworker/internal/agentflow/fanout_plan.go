package agentflow

import (
	"fmt"
	"strings"

	"github.com/seqyuan/ennote/ennoworker/internal/domain"
)

// scalarPortType reports whether a list port's element type is one v1 can hand
// to a child as text. Object elements are the extension point, not a silent
// stringification.
func scalarPortType(itemType string) bool {
	switch strings.TrimSpace(itemType) {
	case domain.PortTypeString, domain.PortTypeInt, domain.PortTypePath,
		domain.PortTypeFile, domain.PortTypeArtifact:
		return true
	}
	return false
}

// FanOutInstanceCount resolves how many child Runs a task dispatches, from the
// frozen inputs alone. It is the single source of that number: the freeze gate
// checks the delegation limits against it and the dispatch loop starts exactly
// that many instances, so the count that was admitted is the count that runs.
//
// With Over the count is len(list) - never clamped into min..max. Clamping would
// silently drop elements above max or invent instances below min, which is a
// wrong result that looks like success. min/max are bounds: a count outside them
// fails here, before any child exists.
//
// Without Over the count is Min, unchanged.
func FanOutInstanceCount(task domain.FlowTask, inputs map[string]any, overPort domain.FlowPort) (int, error) {
	_, count, err := FanOutExpansion(task, inputs, overPort)
	return count, err
}

// FanOutExpansion resolves both the elements and the count, so the gate that
// admits the count and the loop that walks the elements cannot disagree.
func FanOutExpansion(task domain.FlowTask, inputs map[string]any, overPort domain.FlowPort) ([]any, int, error) {
	if task.FanOut == nil {
		return nil, 1, nil
	}
	fanOut := task.FanOut
	var items []any
	count := fanOut.Min
	if over := strings.TrimSpace(fanOut.Over); over != "" {
		var err error
		items, err = FanOutItems(task, inputs, overPort)
		if err != nil {
			return nil, 0, err
		}
		count = len(items)
	}
	if count < fanOut.Min || count > fanOut.Max {
		return nil, 0, domain.NewCodedError(domain.ErrorFanOutCountOutOfRange,
			fmt.Errorf("fan_out over %q resolved %d instances, outside the declared range %d..%d",
				strings.TrimSpace(fanOut.Over), count, fanOut.Min, fanOut.Max))
	}
	return items, count, nil
}

// ExpandItemGoal binds {item} and {item.field} to one element. It runs AFTER the
// goal template's inputs/task/flow.vars references are resolved, and it is a pure
// function of the resolved template and the frozen element: re-dispatching the
// same instance therefore produces the same goal, which is what makes a retry the
// same work.
//
// The node's recorded goal keeps {item} unexpanded - one node, N instances, and
// the instance's own goal lives on its own child Run. A field the element does
// not carry resolves to empty rather than leaking the literal {item.field} to the
// child; freeze guarantees every declared field exists, so this only guards a
// contract breach.
func ExpandItemGoal(goal string, item any) string {
	return goalRefPattern.ReplaceAllStringFunc(goal, func(token string) string {
		raw := token[1 : len(token)-1]
		switch {
		case raw == "item":
			return stringifyValue(item)
		case strings.HasPrefix(raw, "item."):
			if value, ok := lookupPath(item, strings.TrimPrefix(raw, "item.")); ok {
				return stringifyValue(value)
			}
			return ""
		default:
			return token
		}
	})
}

// FanOutItems reads the frozen list a fan_out task expands over, in element
// order. An absent input is an empty list: "nothing matched" is a legitimate
// result, and whether that is acceptable is min's decision, not this function's.
//
// Elements must match the declared element type. A scalar list refuses object
// elements rather than stringifying them, because a stringified object reaches
// the child as plausible text and the Run completes with a wrong answer. An
// object list (overPort.Items == object) accepts object elements; freeze has
// already checked each one against the declared itemFields.
func FanOutItems(task domain.FlowTask, inputs map[string]any, overPort domain.FlowPort) ([]any, error) {
	over := strings.TrimSpace(task.FanOut.Over)
	value, present := inputs[over]
	if !present || value == nil {
		return nil, nil
	}
	items, ok := value.([]any)
	if !ok {
		return nil, domain.NewCodedError(domain.ErrorFanOutOverValueNotList,
			fmt.Errorf("fan_out over %q is %T, not a list", over, value))
	}
	objects := overPort.Items == domain.PortTypeObject
	for index, item := range items {
		switch item.(type) {
		case map[string]any:
			if !objects {
				return nil, domain.NewCodedError(domain.ErrorFanOutItemNotScalar,
					fmt.Errorf("fan_out over %q element %d is an object; the list declares scalar elements", over, index))
			}
		case []any:
			return nil, domain.NewCodedError(domain.ErrorFanOutItemNotScalar,
				fmt.Errorf("fan_out over %q element %d is a list; elements are scalars or objects, not nested lists", over, index))
		}
	}
	return items, nil
}
