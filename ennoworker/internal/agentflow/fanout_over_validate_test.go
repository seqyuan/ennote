package agentflow

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func overGraphYAML(inputs, fanOut string) string {
	return `schemaVersion: 1
id: x
inputs:
` + inputs + `
budget: {max_total_tokens: 10000}
tasks:
  fan:
    hero: reader@1
    goal: "scan the sample"
    fan_out: ` + fanOut + `
`
}

func TestValidationFanOutOver(t *testing.T) {
	listInput := "  samples: {type: list, items: string}\n"

	result := validateDef(t, overGraphYAML(listInput, `{min: 0, max: 8, over: samples}`))
	assert.True(t, result.Valid, "%v", result.Diagnostics)

	objectInput := "  samples: {type: list, items: object, item_fields: {path: {type: string}}}\n"
	result = validateDef(t, overGraphYAML(objectInput, `{min: 0, max: 8, over: samples}`))
	assert.True(t, result.Valid, "an object list with declared fields expands: %v", result.Diagnostics)

	cases := []struct {
		name   string
		inputs string
		fanOut string
		code   string
	}{
		{"unknown input", listInput, `{min: 0, max: 8, over: nope}`, "fan_out_over_unknown_input"},
		{"not a list", "  samples: {type: string}\n", `{min: 0, max: 8, over: samples}`, "fan_out_over_not_list"},
		{"max 0 would fail every non-empty list", listInput, `{min: 0, max: 0, over: samples}`, "fan_out_over_max_required"},
		{"object elements without itemFields", "  samples: {type: list, items: object}\n", `{min: 0, max: 8, over: samples}`, "fan_out_over_items_unsupported"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			result := validateDef(t, overGraphYAML(tc.inputs, tc.fanOut))
			assert.False(t, result.Valid)
			assert.True(t, hasCode(result, tc.code), "%v", result.Diagnostics)
		})
	}
}

// min: 0 is only meaningful with over. Without it there is no list to be empty,
// so the old floor still applies.
func TestValidationFanOutMinFloor(t *testing.T) {
	result := validateDef(t, overGraphYAML("", `{min: 0, max: 8}`))
	assert.False(t, result.Valid)
	assert.True(t, hasCode(result, "fan_out_range_invalid"), "%v", result.Diagnostics)
}

// {item} is only legal where there is a list to bind it: a fan_out task with
// over. Anywhere else it would reach the child as the literal text "{item}".
func TestValidationItemReference(t *testing.T) {
	withGoal := func(goal, fanOut string) string {
		return `schemaVersion: 1
id: x
inputs:
  samples: {type: list, items: string}
budget: {max_total_tokens: 10000}
tasks:
  fan:
    hero: reader@1
    goal: "` + goal + `"
    fan_out: ` + fanOut + `
`
	}

	result := validateDef(t, withGoal("scan {item}", `{min: 0, max: 8, over: samples}`))
	assert.True(t, result.Valid, "%v", result.Diagnostics)

	cases := []struct {
		name string
		yaml string
		code string
	}{
		{"no fan_out at all", `schemaVersion: 1
id: x
budget: {max_total_tokens: 10000}
tasks:
  solo:
    hero: reader@1
    goal: "scan {item}"
`, "item_ref_without_fan_out"},
		{"fan_out without over has no list to bind", withGoal("scan {item}", `{min: 2, max: 8}`), "item_ref_without_fan_out"},
		{"scalar elements have no fields", withGoal("scan {item.path}", `{min: 0, max: 8, over: samples}`), "fan_out_item_field_unsupported"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			result := validateDef(t, tc.yaml)
			assert.False(t, result.Valid)
			assert.True(t, hasCode(result, tc.code), "%v", result.Diagnostics)
		})
	}
}

// {item.field} reads a declared field of an object element. The first segment is
// checked against itemFields (additive: deeper paths and numeric indices keep
// runtime resolution); an undeclared field is a publish error, not a run-time
// surprise.
func TestValidationItemFieldReference(t *testing.T) {
	withGoal := func(goal string) string {
		return `schemaVersion: 1
id: x
inputs:
  samples: {type: list, items: object, item_fields: {path: {type: string}, size: {type: int}}}
budget: {max_total_tokens: 10000}
tasks:
  fan:
    hero: reader@1
    goal: "` + goal + `"
    fan_out: {min: 0, max: 8, over: samples}
`
	}

	for _, goal := range []string{
		"read {item.path}",
		"read {item.path} ({item.size} bytes)",
		"read {item.path.detail}",
		"read {item.0}",
		"read {item}",
	} {
		result := validateDef(t, withGoal(goal))
		assert.True(t, result.Valid, "goal %q: %v", goal, result.Diagnostics)
	}

	result := validateDef(t, withGoal("read {item.missing}"))
	assert.False(t, result.Valid)
	assert.True(t, hasCode(result, "fan_out_item_field_unknown"), "%v", result.Diagnostics)
}

// The admission gate has to count the upper bound when the count comes from a
// list, and its message has to name the field the author wrote.
func TestValidationFanOutOverAdmissionCountsMax(t *testing.T) {
	yaml := `schemaVersion: 1
id: x
inputs:
  samples: {type: list, items: string}
budget: {max_total_tokens: 10000}
tasks:
  fan:
    hero: limited@1
    goal: "scan the sample"
    fan_out: {min: 0, max: 16, over: samples}
`
	v := validator()
	resolver := newStubResolver()
	definition := resolver.heroDefs["reader@1"]
	definition.DelegationPolicy.MaxInvocationsPerParentRun = 4
	definition.DelegationPolicy.MaxConcurrentInstances = 4
	resolver.heroDefs["limited@1"] = definition
	v.Resolver = resolver

	def, err := ParseDefinition([]byte(yaml))
	require.NoError(t, err)
	result := v.Validate(context.Background(), def)
	assert.False(t, result.Valid)
	assert.True(t, hasCode(result, "hero_invocation_limit_exceeded"), "%v", result.Diagnostics)
	assert.True(t, hasCode(result, "hero_concurrency_limit_exceeded"), "%v", result.Diagnostics)
	for _, diagnostic := range result.Diagnostics {
		assert.NotContains(t, diagnostic.Message, "fan_out.min",
			"the author wrote max: 16, so the diagnostic must not name min")
		assert.Contains(t, diagnostic.Message, "fan_out.max")
	}
}
