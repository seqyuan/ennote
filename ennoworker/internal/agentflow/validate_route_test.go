package agentflow

import (
	"strings"
	"testing"

	"github.com/seqyuan/ennote/ennoworker/internal/domain"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// routeGraphYAML embeds a route on a router that depends on a producer declaring
// kind/count outputs, branching to two terminal tasks. The two terminals are
// separated only by the route, so a valid route also exercises the
// terminal-exclusivity integration.
func routeGraphYAML(route string) string {
	return `schemaVersion: 1
id: x
budget: {max_total_tokens: 10000}
tasks:
  producer:
    hero: reader@1
    goal: "produce"
    outputs:
      kind: {type: string}
      count: {type: int}
  router:
    hero: reader@1
    depends: [producer]
    goal: "route"
    route:
` + route + `
  branchA:
    hero: reader@1
    depends: [router]
    goal: "a"
    terminal: {status: success}
  branchB:
    hero: reader@1
    depends: [router]
    goal: "b"
    terminal: {status: success}
`
}

const validRouteBlock = `      - when: {task: producer, field: kind, op: eq, value: a}
        to: branchA
      - to: branchB
`

func TestValidationRouteValid(t *testing.T) {
	result := validateDef(t, routeGraphYAML(validRouteBlock))
	assert.True(t, result.Valid, "%v", result.Diagnostics)
	assert.False(t, hasCode(result, "terminal_not_exclusive"),
		"route-separated terminals must be recognized as mutually exclusive: %v", result.Diagnostics)
}

func TestValidationRouteTargetUnknown(t *testing.T) {
	route := `      - when: {task: producer, field: kind, op: eq, value: a}
        to: ghost
      - to: branchB
`
	result := validateDef(t, routeGraphYAML(route))
	assert.False(t, result.Valid)
	assert.True(t, hasCode(result, "route_target_unknown"), "%v", result.Diagnostics)
}

func TestValidationRouteTargetNotDownstream(t *testing.T) {
	// producer is upstream of the router, not downstream.
	route := `      - when: {task: producer, field: kind, op: eq, value: a}
        to: producer
      - to: branchB
`
	result := validateDef(t, routeGraphYAML(route))
	assert.False(t, result.Valid)
	assert.True(t, hasCode(result, "route_target_not_downstream"), "%v", result.Diagnostics)

	// The router itself is not a downstream target either.
	route = `      - when: {task: producer, field: kind, op: eq, value: a}
        to: router
      - to: branchB
`
	result = validateDef(t, routeGraphYAML(route))
	assert.False(t, result.Valid)
	assert.True(t, hasCode(result, "route_target_not_downstream"), "%v", result.Diagnostics)
}

func TestValidationRouteNoFallback(t *testing.T) {
	// Zero fallbacks.
	route := `      - when: {task: producer, field: kind, op: eq, value: a}
        to: branchA
`
	result := validateDef(t, routeGraphYAML(route))
	assert.False(t, result.Valid)
	assert.True(t, hasCode(result, "route_no_fallback"), "%v", result.Diagnostics)

	// Two fallbacks.
	route = `      - to: branchA
      - to: branchB
`
	result = validateDef(t, routeGraphYAML(route))
	assert.False(t, result.Valid)
	assert.True(t, hasCode(result, "route_no_fallback"), "%v", result.Diagnostics)
}

func TestValidationRouteOpInvalid(t *testing.T) {
	cases := []struct {
		name string
		when string
	}{
		{"status is not a route op (M8)", `{task: producer, field: kind, op: status, value: a}`},
		{"unknown op", `{task: producer, field: kind, op: matches, value: a}`},
		{"regex with a non-string pattern", `{task: producer, field: kind, op: regex, value: 3}`},
		{"regex with an invalid pattern", `{task: producer, field: kind, op: regex, value: "["}`},
		{"regex pattern over 512 bytes", `{task: producer, field: kind, op: regex, value: "` + strings.Repeat("a", 513) + `"}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			route := "      - when: " + tc.when + "\n        to: branchA\n      - to: branchB\n"
			result := validateDef(t, routeGraphYAML(route))
			assert.False(t, result.Valid)
			assert.True(t, hasCode(result, "route_op_invalid"), "%v", result.Diagnostics)
		})
	}

	// A valid bounded regex pattern publishes.
	route := `      - when: {task: producer, field: kind, op: regex, value: "^a.*"}
        to: branchA
      - to: branchB
`
	result := validateDef(t, routeGraphYAML(route))
	assert.True(t, result.Valid, "%v", result.Diagnostics)
}

func TestValidationRouteFieldUnknown(t *testing.T) {
	cases := []struct {
		name string
		when string
	}{
		{"field not in the declared schema", `{task: producer, field: missing, op: eq, value: a}`},
		{"unknown producer task", `{task: ghost, field: kind, op: eq, value: a}`},
		{"producer is downstream, not upstream", `{task: branchA, field: kind, op: eq, value: a}`},
		{"empty field", `{task: producer, field: "", op: eq, value: a}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			route := "      - when: " + tc.when + "\n        to: branchA\n      - to: branchB\n"
			result := validateDef(t, routeGraphYAML(route))
			assert.False(t, result.Valid)
			assert.True(t, hasCode(result, "route_field_unknown"), "%v", result.Diagnostics)
		})
	}
}

// The field check is additive like goal_ref_unknown_field: a producer that
// declares no outputs is not checked at publish (runtime resolves the payload).
func TestValidationRouteFieldAdditive(t *testing.T) {
	yaml := `schemaVersion: 1
id: x
budget: {max_total_tokens: 10000}
tasks:
  producer:
    hero: reader@1
    goal: "produce"
  router:
    hero: reader@1
    depends: [producer]
    goal: "route"
    route:
      - when: {task: producer, field: anything, op: eq, value: a}
        to: branchA
      - to: branchB
  branchA:
    hero: reader@1
    depends: [router]
    goal: "a"
    terminal: {status: success}
  branchB:
    hero: reader@1
    depends: [router]
    goal: "b"
    terminal: {status: success}
`
	result := validateDef(t, yaml)
	assert.True(t, result.Valid, "a producer without outputs stays additive: %v", result.Diagnostics)
}

// The router itself is a valid producer: reading its own output is upstream by
// definition (a task reaches itself).
func TestValidationRouteSelfProducer(t *testing.T) {
	yaml := `schemaVersion: 1
id: x
budget: {max_total_tokens: 10000}
tasks:
  router:
    hero: reader@1
    goal: "route"
    outputs:
      kind: {type: string}
    route:
      - when: {task: router, field: kind, op: eq, value: a}
        to: branchA
      - to: branchB
  branchA:
    hero: reader@1
    depends: [router]
    goal: "a"
    terminal: {status: success}
  branchB:
    hero: reader@1
    depends: [router]
    goal: "b"
    terminal: {status: success}
`
	result := validateDef(t, yaml)
	assert.True(t, result.Valid, "%v", result.Diagnostics)
}

func TestValidationRouteNotSupported(t *testing.T) {
	checkTask := `schemaVersion: 1
id: x
budget: {max_total_tokens: 10000}
tasks:
  gate:
    type: check
    command: "sh -c true"
    route:
      - to: next
  next:
    hero: reader@1
    depends: [gate]
    goal: "n"
    terminal: {status: success}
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
    route:
      - to: producer
`
	for _, yaml := range []string{checkTask, terminalTask} {
		result := validateDef(t, yaml)
		assert.False(t, result.Valid)
		assert.True(t, hasCode(result, "route_not_supported"), "%v", result.Diagnostics)
	}
}

// Every supported op publishes on a declared field.
func TestValidationRouteAllOps(t *testing.T) {
	for _, op := range []string{"eq", "neq", "contains", "gt", "lt"} {
		t.Run(op, func(t *testing.T) {
			field := "kind"
			value := "a"
			if op == "gt" || op == "lt" {
				field = "count"
				value = "3"
			}
			route := "      - when: {task: producer, field: " + field + ", op: " + op + ", value: " + value + "}\n        to: branchA\n      - to: branchB\n"
			result := validateDef(t, routeGraphYAML(route))
			assert.True(t, result.Valid, "%v", result.Diagnostics)
		})
	}
}

// M5: adding the omitempty Route field must not change the digest of any
// definition that does not declare a route.
func TestConfigDigestUnchangedByRouteField(t *testing.T) {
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
		"the route field is omitempty: a definition without it must digest exactly as before")

	scan := def.Tasks["scan"]
	scan.Route = []domain.FlowRouteEntry{}
	def.Tasks["scan"] = scan
	emptyDigest, err := ConfigDigest(def)
	require.NoError(t, err)
	assert.Equal(t, digest, emptyDigest, "an explicitly empty route slice marshals away")
}
