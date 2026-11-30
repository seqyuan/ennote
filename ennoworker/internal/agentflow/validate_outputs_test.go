package agentflow

import (
	"strings"
	"testing"

	"github.com/seqyuan/ennote/ennoworker/internal/domain"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func outputsGraphYAML(outputs string) string {
	return `schemaVersion: 1
id: x
budget: {max_total_tokens: 10000}
tasks:
  producer:
    hero: reader@1
    goal: "produce"
    outputs:
` + outputs + `
`
}

// One vocabulary check covers every declared port: flow inputs, flow outputs,
// and task outputs. A misspelled type must fail publish wherever it appears,
// because freeze compares input values against these types.
func TestValidationOutputTypeInvalid(t *testing.T) {
	cases := []struct {
		name string
		yaml string
	}{
		{"unknown flow input type", `schemaVersion: 1
id: x
inputs:
  target: {type: nonsense}
budget: {max_total_tokens: 10000}
tasks:
  a: {hero: reader@1, goal: g}
`},
		{"unknown flow output type", `schemaVersion: 1
id: x
outputs:
  report: {type: nonsense}
budget: {max_total_tokens: 10000}
tasks:
  a: {hero: reader@1, goal: g}
`},
		{"unknown task output type", outputsGraphYAML("      summary: {type: nonsense}\n")},
		{"items on a non-list port", outputsGraphYAML("      summary: {type: string, items: int}\n")},
		{"recursive lists are not v1", outputsGraphYAML("      samples: {type: list, items: list}\n")},
		{"itemFields on a non-object list", outputsGraphYAML("      samples: {type: list, items: string, item_fields: {path: {type: string}}}\n")},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			result := validateDef(t, tc.yaml)
			assert.False(t, result.Valid)
			assert.True(t, hasCode(result, "output_type_invalid"), "%v", result.Diagnostics)
		})
	}

	valid := outputsGraphYAML(`      summary: {type: string}
      count: {type: int}
      target: {type: path}
      report: {type: file}
      result: {type: artifact}
      samples: {type: list, items: string}
      objects: {type: list, items: object, item_fields: {path: {type: string}, size: {type: int}}}
`)
	result := validateDef(t, valid)
	assert.True(t, result.Valid, "%v", result.Diagnostics)
}

// Object list elements are the extension point: they must declare their fields,
// every field must be a scalar, and a well-formed object list publishes. The
// field schema is what lets {item.field} be checked at publish rather than
// surprising the reader at run time.
func TestValidationObjectElementFields(t *testing.T) {
	noFields := outputsGraphYAML("      samples: {type: list, items: object}\n")
	result := validateDef(t, noFields)
	assert.False(t, result.Valid)
	assert.True(t, hasCode(result, "item_fields_required"), "%v", result.Diagnostics)

	nestedField := outputsGraphYAML("      samples: {type: list, items: object, item_fields: {path: {type: list}}}\n")
	result = validateDef(t, nestedField)
	assert.False(t, result.Valid)
	assert.True(t, hasCode(result, "item_field_type_invalid"), "%v", result.Diagnostics)

	ok := outputsGraphYAML("      samples: {type: list, items: object, item_fields: {path: {type: string}}}\n")
	result = validateDef(t, ok)
	assert.True(t, result.Valid, "%v", result.Diagnostics)
}

// A check gate's payload is the framework's fixed shape and a terminal is
// never dispatched: neither has a payload the fold could check, so declaring
// outputs there is refused (same shape as acceptance_not_supported).
func TestValidationOutputsNotSupported(t *testing.T) {
	checkTask := `schemaVersion: 1
id: x
budget: {max_total_tokens: 10000}
tasks:
  gate:
    type: check
    command: "test -f out.txt"
    outputs:
      pass: {type: string}
`
	terminalTask := `schemaVersion: 1
id: x
budget: {max_total_tokens: 10000}
tasks:
  producer: {hero: reader@1, goal: g}
  done:
    hero: reader@1
    depends: [producer]
    goal: "finish"
    terminal: {status: success}
    outputs:
      summary: {type: string}
`
	for _, yaml := range []string{checkTask, terminalTask} {
		result := validateDef(t, yaml)
		assert.False(t, result.Valid)
		assert.True(t, hasCode(result, "outputs_not_supported"), "%v", result.Diagnostics)
	}
}

func goalRefGraphYAML(producerOutputs, consumerGoal string) string {
	outputsBlock := ""
	if producerOutputs != "" {
		outputsBlock = "    outputs:\n" + producerOutputs
	}
	return `schemaVersion: 1
id: x
budget: {max_total_tokens: 10000}
tasks:
  producer:
    hero: reader@1
    goal: "produce"
` + outputsBlock + `  consumer:
    hero: reader@1
    depends: [producer]
    goal: "` + consumerGoal + `"
`
}

// The schema check is first-segment only and additive: a producer without
// outputs is not checked, deeper paths keep runtime resolution, and a numeric
// first segment is an array index (a fan_out aggregate), not a field name.
func TestValidationGoalRefUnknownField(t *testing.T) {
	declared := "      summary: {type: string}\n"

	result := validateDef(t, goalRefGraphYAML(declared, "read {task.producer.output.summary}"))
	assert.True(t, result.Valid, "%v", result.Diagnostics)

	result = validateDef(t, goalRefGraphYAML(declared, "read {task.producer.output.summary.detail}"))
	assert.True(t, result.Valid, "deep references keep runtime resolution: %v", result.Diagnostics)

	result = validateDef(t, goalRefGraphYAML(declared, "read {task.producer.output.0}"))
	assert.True(t, result.Valid, "a numeric first segment is an index: %v", result.Diagnostics)

	result = validateDef(t, goalRefGraphYAML(declared, "read {task.producer.output}"))
	assert.True(t, result.Valid, "the whole payload needs no field: %v", result.Diagnostics)

	result = validateDef(t, goalRefGraphYAML("", "read {task.producer.output.anything}"))
	assert.True(t, result.Valid, "a producer without outputs stays additive: %v", result.Diagnostics)

	result = validateDef(t, goalRefGraphYAML(declared, "read {task.producer.output.missing}"))
	assert.False(t, result.Valid)
	assert.True(t, hasCode(result, "goal_ref_unknown_field"), "%v", result.Diagnostics)
}

// The removed task-level `output` key never took effect; the unknown-field
// diagnostic must say so and point at `outputs`, not leave the author guessing.
func TestValidationOutputKeyMigrationHint(t *testing.T) {
	yaml := `schemaVersion: 1
id: x
budget: {max_total_tokens: 10000}
tasks:
  a:
    hero: reader@1
    goal: g
    output: report
`
	result := validateDef(t, yaml)
	assert.False(t, result.Valid)
	require.True(t, hasCode(result, "flow_task_unknown_field"), "%v", result.Diagnostics)
	for _, diagnostic := range result.Diagnostics {
		if diagnostic.Code == "flow_task_unknown_field" {
			assert.Contains(t, diagnostic.Message, "outputs")
			assert.Contains(t, diagnostic.Message, "never took effect")
		}
	}
}

// Duplicate output keys cannot reach validation: yaml.v3 rejects them at parse
// with the offending line. This pins that fact so nobody adds a dead
// post-parse duplicate check (or weakens the parser into silently keeping one).
func TestDuplicateOutputKeysFailParse(t *testing.T) {
	yaml := outputsGraphYAML("      summary: {type: string}\n      summary: {type: int}\n")
	_, err := ParseDefinition([]byte(yaml))
	require.Error(t, err)
	assert.True(t, strings.Contains(err.Error(), "already defined"), "%v", err)
}

// M5: adding the omitempty Outputs field must not change the digest of any
// definition that does not declare outputs. The baseline below was computed
// before the field existed; an existing revision's stored digest must still
// verify against the new code.
func TestConfigDigestUnchangedByOutputsField(t *testing.T) {
	yaml := `schemaVersion: 1
id: digest-fixture
budget: {max_total_tokens: 10000}
inputs:
  target: {type: path, required: true}
tasks:
  scan:
    hero: reader@1
    goal: "scan {inputs.target}"
  report:
    hero: reader@1
    depends: [scan]
    goal: "summarize {task.scan.output}"
    terminal: {status: success, output: summary}
`
	def, err := ParseDefinition([]byte(yaml))
	require.NoError(t, err)
	digest, err := ConfigDigest(def)
	require.NoError(t, err)
	assert.Equal(t, "f936c01f0909b0bbf519b40a707eac0dd29c8d2c72bd0285a62ccdceebd2d7e3", digest,
		"the outputs field is omitempty: a definition without it must digest exactly as before")

	scan := def.Tasks["scan"]
	scan.Outputs = map[string]domain.FlowPort{}
	def.Tasks["scan"] = scan
	emptyDigest, err := ConfigDigest(def)
	require.NoError(t, err)
	assert.Equal(t, digest, emptyDigest, "an explicitly empty outputs map marshals away")
}

// A declared schema is a floor, not a ceiling: the publish check accepts any
// superset of fields at runtime, and a task without outputs keeps publishing
// exactly as before.
func TestOutputsWithoutDeclarationStayAdditive(t *testing.T) {
	result := validateDef(t, outputsGraphYAML("      summary: {type: string}\n      extra: {type: int}\n"))
	assert.True(t, result.Valid, "%v", result.Diagnostics)

	result = validateDef(t, goalRefGraphYAML("      summary: {type: string}\n", "read {task.producer.output}"))
	assert.True(t, result.Valid, "%v", result.Diagnostics)
}
