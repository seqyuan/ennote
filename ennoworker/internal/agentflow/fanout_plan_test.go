package agentflow

import (
	"encoding/json"
	"testing"

	"github.com/seqyuan/ennote/ennoworker/internal/domain"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func overTask(min, max int) domain.FlowTask {
	return domain.FlowTask{
		Type: domain.FlowTaskHero, Hero: "reader@1", Goal: "scan {item}",
		FanOut: &domain.FlowFanOut{Min: min, Max: max, Over: "samples"},
	}
}

func listInputs(values ...any) map[string]any {
	return map[string]any{"samples": values}
}

func scalarOverPort() domain.FlowPort {
	return domain.FlowPort{Type: domain.PortTypeList, Items: domain.PortTypeString}
}

func objectOverPort() domain.FlowPort {
	return domain.FlowPort{
		Type: domain.PortTypeList, Items: domain.PortTypeObject,
		ItemFields: map[string]domain.FlowPort{
			"path": {Type: domain.PortTypeString},
			"size": {Type: domain.PortTypeInt},
		},
	}
}

// The count is the list length, never the range clamped onto it: clamping would
// drop elements above max or invent instances below min, and both look like
// success.
func TestFanOutCountIsListLength(t *testing.T) {
	task := overTask(1, 8)
	for _, length := range []int{1, 3, 8} {
		values := make([]any, length)
		for i := range values {
			values[i] = "s"
		}
		count, err := FanOutInstanceCount(task, listInputs(values...), scalarOverPort())
		require.NoError(t, err)
		assert.Equal(t, length, count)
	}
}

func TestFanOutCountOutOfRangeFails(t *testing.T) {
	cases := []struct {
		name   string
		min    int
		max    int
		values []any
	}{
		{"above max is not truncated", 1, 2, []any{"a", "b", "c"}},
		{"below min is not padded", 3, 8, []any{"a"}},
		{"empty list with min 1", 1, 8, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := FanOutInstanceCount(overTask(tc.min, tc.max), listInputs(tc.values...), scalarOverPort())
			require.Error(t, err)
			assert.Equal(t, domain.ErrorFanOutCountOutOfRange, domain.ErrorCodeOf(err))
		})
	}
}

// An empty list is a legitimate result when the author said min: 0, and a
// failure when they said min: 1. Both branches have to be reachable.
func TestFanOutEmptyListBothBranches(t *testing.T) {
	count, err := FanOutInstanceCount(overTask(0, 8), listInputs(), scalarOverPort())
	require.NoError(t, err)
	assert.Equal(t, 0, count)

	count, err = FanOutInstanceCount(overTask(0, 8), map[string]any{}, scalarOverPort())
	require.NoError(t, err, "an absent input reads as an empty list")
	assert.Equal(t, 0, count)

	_, err = FanOutInstanceCount(overTask(1, 8), listInputs(), scalarOverPort())
	assert.Equal(t, domain.ErrorFanOutCountOutOfRange, domain.ErrorCodeOf(err))
}

func TestFanOutWithoutOverKeepsMin(t *testing.T) {
	task := domain.FlowTask{FanOut: &domain.FlowFanOut{Min: 3, Max: 8}}
	count, err := FanOutInstanceCount(task, map[string]any{}, domain.FlowPort{})
	require.NoError(t, err)
	assert.Equal(t, 3, count)
}

// A value of the wrong shape must fail loud. Stringifying it would hand the
// child plausible text and complete the Run with a wrong answer.
func TestFanOutItemsRejectsNonListAndNonScalar(t *testing.T) {
	_, err := FanOutInstanceCount(overTask(0, 8), map[string]any{"samples": "not a list"}, scalarOverPort())
	assert.Equal(t, domain.ErrorFanOutOverValueNotList, domain.ErrorCodeOf(err))

	_, err = FanOutInstanceCount(overTask(0, 8), listInputs(map[string]any{"path": "a"}), scalarOverPort())
	assert.Equal(t, domain.ErrorFanOutItemNotScalar, domain.ErrorCodeOf(err))

	_, err = FanOutInstanceCount(overTask(0, 8), listInputs([]any{"nested"}), scalarOverPort())
	assert.Equal(t, domain.ErrorFanOutItemNotScalar, domain.ErrorCodeOf(err))
}

// An object list accepts object elements (freeze checks their fields); a nested
// list is still refused, and a scalar list still refuses an object element.
func TestFanOutItemsObjectElements(t *testing.T) {
	objects := []any{
		map[string]any{"path": "a", "size": float64(1)},
		map[string]any{"path": "b", "size": float64(2)},
	}
	items, count, err := FanOutExpansion(overTask(0, 8), listInputs(objects...), objectOverPort())
	require.NoError(t, err)
	assert.Equal(t, 2, count)
	assert.Len(t, items, 2)

	_, err = FanOutInstanceCount(overTask(0, 8), listInputs([]any{"nested"}), objectOverPort())
	assert.Equal(t, domain.ErrorFanOutItemNotScalar, domain.ErrorCodeOf(err))

	_, err = FanOutInstanceCount(overTask(0, 8), listInputs(map[string]any{"path": "a"}), scalarOverPort())
	assert.Equal(t, domain.ErrorFanOutItemNotScalar, domain.ErrorCodeOf(err))
}

// {item.field} binds per instance from the object element; bare {item} renders
// the whole element. Re-dispatching the same element is the same goal (a retry is
// the same work), and a field the element lacks never leaks the literal token.
func TestExpandItemGoalObjectFields(t *testing.T) {
	item := map[string]any{"path": "outputs/a.csv", "size": float64(3)}
	goal := "read {item.path} ({item.size} bytes) from {item}"
	expanded := ExpandItemGoal(goal, item)
	assert.Contains(t, expanded, "read outputs/a.csv (3 bytes) from ")
	assert.Contains(t, expanded, `"path":"outputs/a.csv"`)
	assert.NotContains(t, expanded, "{item")
	assert.Equal(t, expanded, ExpandItemGoal(goal, item), "same element, same goal")

	assert.Equal(t, "scan outputs/a.csv", ExpandItemGoal("scan {item.path}", item))
	assert.Equal(t, "scan ", ExpandItemGoal("scan {item.missing}", item), "a missing field resolves to empty, not the literal token")
	assert.Equal(t, "scan a", ExpandItemGoal("scan {item}", "a"), "scalar element still binds bare {item}")
}

// The freeze gate and the dispatch loop must read the same number from the same
// frozen payload, including after a JSON round trip through inputs_json.
func TestFanOutCountSurvivesFrozenInputsRoundTrip(t *testing.T) {
	task := overTask(0, 8)
	inputs := listInputs("a", "b", "c")
	direct, err := FanOutInstanceCount(task, inputs, scalarOverPort())
	require.NoError(t, err)

	encoded, err := json.Marshal(inputs)
	require.NoError(t, err)
	var decoded map[string]any
	require.NoError(t, json.Unmarshal(encoded, &decoded))
	roundTripped, err := FanOutInstanceCount(task, decoded, scalarOverPort())
	require.NoError(t, err)
	assert.Equal(t, direct, roundTripped)
}
