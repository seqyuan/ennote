package agentflow

import (
	"encoding/json"
	"testing"

	"github.com/seqyuan/ennote/ennoworker/internal/domain"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The matcher is shared by freeze and fold, so its vocabulary is the whole v1
// port set and its value shapes are what encoding/json produces.
func TestPortValueMismatch(t *testing.T) {
	cases := []struct {
		name    string
		port    domain.FlowPort
		value   any
		matches bool
	}{
		{"string accepts string", domain.FlowPort{Type: domain.PortTypeString}, "x", true},
		{"empty type means string", domain.FlowPort{}, "x", true},
		{"string rejects number", domain.FlowPort{Type: domain.PortTypeString}, float64(3), false},
		{"string rejects bool", domain.FlowPort{Type: domain.PortTypeString}, true, false},
		{"string rejects null", domain.FlowPort{Type: domain.PortTypeString}, nil, false},
		{"path accepts string", domain.FlowPort{Type: domain.PortTypePath}, "outputs/a.md", true},
		{"file accepts string", domain.FlowPort{Type: domain.PortTypeFile}, "outputs/a.md", true},
		{"artifact accepts string", domain.FlowPort{Type: domain.PortTypeArtifact}, "report", true},
		{"int accepts whole float64", domain.FlowPort{Type: domain.PortTypeInt}, float64(3), true},
		{"int accepts zero", domain.FlowPort{Type: domain.PortTypeInt}, float64(0), true},
		{"int accepts negative", domain.FlowPort{Type: domain.PortTypeInt}, float64(-7), true},
		{"int accepts Go int", domain.FlowPort{Type: domain.PortTypeInt}, 3, true},
		{"int rejects fractional", domain.FlowPort{Type: domain.PortTypeInt}, 3.5, false},
		{"int rejects string", domain.FlowPort{Type: domain.PortTypeInt}, "3", false},
		{"int rejects bool", domain.FlowPort{Type: domain.PortTypeInt}, false, false},
		{"list accepts array of strings", domain.FlowPort{Type: domain.PortTypeList, Items: domain.PortTypeString},
			[]any{"a", "b"}, true},
		{"list defaults items to string", domain.FlowPort{Type: domain.PortTypeList}, []any{"a"}, true},
		{"list accepts empty array", domain.FlowPort{Type: domain.PortTypeList}, []any{}, true},
		{"list of int accepts whole numbers", domain.FlowPort{Type: domain.PortTypeList, Items: domain.PortTypeInt},
			[]any{float64(1), float64(2)}, true},
		{"list rejects wrong element", domain.FlowPort{Type: domain.PortTypeList, Items: domain.PortTypeInt},
			[]any{float64(1), "two"}, false},
		{"list rejects scalar", domain.FlowPort{Type: domain.PortTypeList}, "a", false},
		{"list rejects null", domain.FlowPort{Type: domain.PortTypeList}, nil, false},
		{"list rejects object", domain.FlowPort{Type: domain.PortTypeList}, map[string]any{}, false},
		{"object list accepts matching elements", domain.FlowPort{Type: domain.PortTypeList, Items: domain.PortTypeObject,
			ItemFields: map[string]domain.FlowPort{"path": {Type: domain.PortTypeString}, "size": {Type: domain.PortTypeInt}}},
			[]any{map[string]any{"path": "a", "size": float64(1)}}, true},
		{"object list rejects missing field", domain.FlowPort{Type: domain.PortTypeList, Items: domain.PortTypeObject,
			ItemFields: map[string]domain.FlowPort{"path": {Type: domain.PortTypeString}}},
			[]any{map[string]any{"size": float64(1)}}, false},
		{"object list rejects wrong field type", domain.FlowPort{Type: domain.PortTypeList, Items: domain.PortTypeObject,
			ItemFields: map[string]domain.FlowPort{"size": {Type: domain.PortTypeInt}}},
			[]any{map[string]any{"size": "big"}}, false},
		{"object element allows extra fields", domain.FlowPort{Type: domain.PortTypeObject,
			ItemFields: map[string]domain.FlowPort{"path": {Type: domain.PortTypeString}}},
			map[string]any{"path": "a", "extra": true}, true},
		{"object element rejects scalar", domain.FlowPort{Type: domain.PortTypeObject,
			ItemFields: map[string]domain.FlowPort{"path": {Type: domain.PortTypeString}}}, "a", false},
		{"unknown port type fails closed", domain.FlowPort{Type: "text"}, "x", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			reason := PortValueMismatch(tc.port, tc.value)
			if tc.matches {
				assert.Empty(t, reason)
			} else {
				assert.NotEmpty(t, reason)
			}
		})
	}
}

// A JSON round-trip is the real path: every number arrives as float64, so a
// whole number must still satisfy an int port after decoding.
func TestPortValueMismatchJSONRoundTrip(t *testing.T) {
	var payload map[string]any
	require.NoError(t, json.Unmarshal([]byte(`{"n": 3, "f": 3.5, "s": "x", "l": [1, 2]}`), &payload))

	assert.Empty(t, PortValueMismatch(domain.FlowPort{Type: domain.PortTypeInt}, payload["n"]))
	assert.NotEmpty(t, PortValueMismatch(domain.FlowPort{Type: domain.PortTypeInt}, payload["f"]))
	assert.Empty(t, PortValueMismatch(domain.FlowPort{Type: domain.PortTypeString}, payload["s"]))
	assert.Empty(t, PortValueMismatch(domain.FlowPort{Type: domain.PortTypeList, Items: domain.PortTypeInt}, payload["l"]))
}

// The mismatch reason names the expected type and the actual JSON kind so a
// freeze refusal is actionable without reading the definition.
func TestPortValueMismatchReason(t *testing.T) {
	reason := PortValueMismatch(domain.FlowPort{Type: domain.PortTypeInt}, "3")
	assert.Contains(t, reason, "int")
	assert.Contains(t, reason, "string")

	reason = PortValueMismatch(domain.FlowPort{Type: domain.PortTypeList, Items: domain.PortTypeInt},
		[]any{float64(1), "two"})
	assert.Contains(t, reason, "element 1")
}
