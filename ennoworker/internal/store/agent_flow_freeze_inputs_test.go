package store_test

import (
	"encoding/json"
	"testing"

	"github.com/seqyuan/ennote/ennoworker/internal/domain"
	"github.com/seqyuan/ennote/ennoworker/internal/store"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func typedInputsDef() *domain.FlowDefinition {
	return &domain.FlowDefinition{
		SchemaVersion: domain.FlowSchemaVersion,
		ID:            "typed-inputs",
		Inputs: map[string]domain.FlowPort{
			"topic":   {Type: domain.PortTypeString},
			"count":   {Type: domain.PortTypeInt},
			"samples": {Type: domain.PortTypeList, Items: domain.PortTypeString},
		},
	}
}

// A declared port gates the frozen value's type, not just its name: a wrongly
// typed input fails the Run start with a named code before anything is frozen.
func TestNormalizeFlowInputsTypeMismatch(t *testing.T) {
	cases := []struct {
		name   string
		inputs map[string]any
	}{
		{"string port given number", map[string]any{"topic": float64(3)}},
		{"int port given string", map[string]any{"count": "3"}},
		{"int port given fraction", map[string]any{"count": 3.5}},
		{"list port given scalar", map[string]any{"samples": "a"}},
		{"list element wrong type", map[string]any{"samples": []any{"a", float64(2)}}},
		{"bool matches nothing", map[string]any{"topic": true}},
		{"null matches nothing", map[string]any{"topic": nil}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := store.NormalizeFlowInputs(typedInputsDef(), tc.inputs, nil)
			require.Error(t, err)
			assert.Equal(t, domain.ErrorInputTypeMismatch, domain.ErrorCodeOf(err))
		})
	}
}

// Matching values freeze unchanged, including a JSON-decoded whole number for
// an int port, and vars pass through untouched.
func TestNormalizeFlowInputsAcceptsMatchingTypes(t *testing.T) {
	var decoded map[string]any
	require.NoError(t, json.Unmarshal([]byte(`{"count": 3}`), &decoded))
	inputs := map[string]any{"topic": "x", "count": decoded["count"], "samples": []any{"a", "b"}}

	encoded, err := store.NormalizeFlowInputs(typedInputsDef(), inputs, map[string]any{"run": "r1"})
	require.NoError(t, err)

	var frozen store.FlowDefinitionInputs
	require.NoError(t, json.Unmarshal(encoded, &frozen))
	assert.Equal(t, "x", frozen.Inputs["topic"])
	assert.Equal(t, float64(3), frozen.Inputs["count"])
	assert.Equal(t, []any{"a", "b"}, frozen.Inputs["samples"])
	assert.Equal(t, map[string]any{"run": "r1"}, frozen.Vars)
}

// The name gate keeps its historical behavior and fires before the type gate.
func TestNormalizeFlowInputsUnknownNameStillRejected(t *testing.T) {
	_, err := store.NormalizeFlowInputs(typedInputsDef(), map[string]any{"tpoic": "x"}, nil)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "unknown flow inputs")
	assert.Contains(t, err.Error(), "tpoic")
}

// The refusal names every mismatching input in sorted order, so one start
// reports all problems instead of one per retry.
func TestNormalizeFlowInputsReportsAllMismatches(t *testing.T) {
	_, err := store.NormalizeFlowInputs(typedInputsDef(),
		map[string]any{"topic": float64(1), "count": "3"}, nil)
	require.Error(t, err)
	assert.Equal(t, domain.ErrorInputTypeMismatch, domain.ErrorCodeOf(err))
	assert.Contains(t, err.Error(), `input "count"`)
	assert.Contains(t, err.Error(), `input "topic"`)
}

// An empty port type means string, mirroring parse normalization; a string
// value freezes exactly as it did before the type gate existed.
func TestNormalizeFlowInputsEmptyPortTypeDefaultsToString(t *testing.T) {
	def := &domain.FlowDefinition{
		SchemaVersion: domain.FlowSchemaVersion, ID: "untyped",
		Inputs: map[string]domain.FlowPort{"payload": {}},
	}
	encoded, err := store.NormalizeFlowInputs(def, map[string]any{"payload": "text"}, nil)
	require.NoError(t, err)
	assert.NotEmpty(t, encoded)
}
