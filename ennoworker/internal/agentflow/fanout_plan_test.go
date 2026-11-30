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
		count, err := FanOutInstanceCount(task, listInputs(values...))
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
			_, err := FanOutInstanceCount(overTask(tc.min, tc.max), listInputs(tc.values...))
			require.Error(t, err)
			assert.Equal(t, domain.ErrorFanOutCountOutOfRange, domain.ErrorCodeOf(err))
		})
	}
}

// An empty list is a legitimate result when the author said min: 0, and a
// failure when they said min: 1. Both branches have to be reachable.
func TestFanOutEmptyListBothBranches(t *testing.T) {
	count, err := FanOutInstanceCount(overTask(0, 8), listInputs())
	require.NoError(t, err)
	assert.Equal(t, 0, count)

	count, err = FanOutInstanceCount(overTask(0, 8), map[string]any{})
	require.NoError(t, err, "an absent input reads as an empty list")
	assert.Equal(t, 0, count)

	_, err = FanOutInstanceCount(overTask(1, 8), listInputs())
	assert.Equal(t, domain.ErrorFanOutCountOutOfRange, domain.ErrorCodeOf(err))
}

func TestFanOutWithoutOverKeepsMin(t *testing.T) {
	task := domain.FlowTask{FanOut: &domain.FlowFanOut{Min: 3, Max: 8}}
	count, err := FanOutInstanceCount(task, map[string]any{})
	require.NoError(t, err)
	assert.Equal(t, 3, count)
}

// A value of the wrong shape must fail loud. Stringifying it would hand the
// child plausible text and complete the Run with a wrong answer.
func TestFanOutItemsRejectsNonListAndNonScalar(t *testing.T) {
	_, err := FanOutInstanceCount(overTask(0, 8), map[string]any{"samples": "not a list"})
	assert.Equal(t, domain.ErrorFanOutOverValueNotList, domain.ErrorCodeOf(err))

	_, err = FanOutInstanceCount(overTask(0, 8), listInputs(map[string]any{"path": "a"}))
	assert.Equal(t, domain.ErrorFanOutItemNotScalar, domain.ErrorCodeOf(err))

	_, err = FanOutInstanceCount(overTask(0, 8), listInputs([]any{"nested"}))
	assert.Equal(t, domain.ErrorFanOutItemNotScalar, domain.ErrorCodeOf(err))
}

// The freeze gate and the dispatch loop must read the same number from the same
// frozen payload, including after a JSON round trip through inputs_json.
func TestFanOutCountSurvivesFrozenInputsRoundTrip(t *testing.T) {
	task := overTask(0, 8)
	inputs := listInputs("a", "b", "c")
	direct, err := FanOutInstanceCount(task, inputs)
	require.NoError(t, err)

	encoded, err := json.Marshal(inputs)
	require.NoError(t, err)
	var decoded map[string]any
	require.NoError(t, json.Unmarshal(encoded, &decoded))
	roundTripped, err := FanOutInstanceCount(task, decoded)
	require.NoError(t, err)
	assert.Equal(t, direct, roundTripped)
}
