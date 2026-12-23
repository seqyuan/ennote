package api

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/seqyuan/ennote/ennoworker/internal/artifacts"
	"github.com/seqyuan/ennote/ennoworker/internal/domain"
	"github.com/seqyuan/ennote/ennoworker/internal/fileconfig"
	"github.com/seqyuan/ennote/ennoworker/internal/globalsource"
	"github.com/seqyuan/ennote/ennoworker/internal/graphbuilder"
	"github.com/seqyuan/ennote/ennoworker/internal/graphrun"
	"github.com/seqyuan/ennote/ennoworker/internal/herobuilder"
	"github.com/seqyuan/ennote/ennoworker/internal/heroesource"
	"github.com/seqyuan/ennote/ennoworker/internal/packinstall"
	"github.com/seqyuan/ennote/ennoworker/internal/projectstore"
	"github.com/seqyuan/ennote/ennoworker/internal/prompts"
	"github.com/seqyuan/ennote/ennoworker/internal/skillsmgmt"
	"github.com/seqyuan/ennote/ennoworker/internal/store"
	"github.com/seqyuan/ennote/ennoworker/internal/systemprompt"
	"github.com/seqyuan/ennote/ennoworker/internal/workspace"
	"github.com/stretchr/testify/require"
	"github.com/xuri/excelize/v2"
)

// Contract samples: the JSON the Worker answers for a route, stored per
// (operation, status) and checked against the contract's declared response type by
// `tsc` (scripts/generate-contract-samples.mjs writes the assertions).
//
// Why this exists: `generate:api` proves the generated types match the YAML, and
// the router parity test proves the mux serves the declared operations. Neither
// proves a handler's JSON matches the type it promised, so a renamed or dropped
// field is invisible until a client reads `undefined` from it.
//
// What is checked: required properties, property types, and any property the
// schema does not declare — `openapi-typescript` emits no index signature, so the
// fresh-literal excess-property check applies wherever the object is closed with
// additionalProperties: false.
//
// Deliberately not covered:
//
//   - format, pattern, minimum and cross-field constraints. TypeScript has no
//     notion of them, and re-implementing a validator is a new liability.
//   - status codes, response headers and Content-Type as a property of the
//     handler. The sample is named after the status that was observed; nothing
//     proves the handler could not have answered another one.
//   - any operation without a sample. The list below is an explicit act: adding an
//     endpoint is a decision, and the sample is what makes its shape reviewable.
//     A change to a sampled handler shows up as a diff in this test.
//
// Some sample fields come from the fixture rather than from the handler under
// test, and a diff in them is noise: `name: "api"` (seeded project), `version`
// ("dev" without build info), `sandbox: "none"` and `degraded: true` (the fixture
// runs without isolation). Everything else is produced by the route.
const contractSampleUpdateEnv = "ENNOTE_UPDATE_CONTRACT_SAMPLES"

const contractSampleDirectory = "testdata/contract-samples"

// contractSampleRequest names the route by its contract spelling and lets record
// perform the request, so a sample cannot be attributed to an operation the
// request never reached: the route, the parameter values and the operation name
// come from one place.
type contractSampleRequest struct {
	method string
	// route is the contract's path template, e.g. "/v1/sessions/{sessionID}/messages".
	route  string
	values map[string]string
	query  map[string]string
	body   any
	// rawBody carries a non-JSON request body (multipart upload); the caller
	// supplies the Content-Type through header.
	rawBody []byte
	header  map[string]string
	auth    bool
	status  int
}

type contractSamples struct {
	t       *testing.T
	handler http.Handler
	// operations is the contract's route → method → operationId, read by the same
	// parser the parity test uses.
	operations map[string]map[string]string
	seen       map[string]struct{}
	volatile   normalizer
}

// record performs the request, checks the status the operation declares, and
// compares the body against the stored sample — or rewrites the sample when the
// update variable is set. It returns the recorder so the caller can read ids out
// of a response it just created.
func (s *contractSamples) record(request contractSampleRequest) *httptest.ResponseRecorder {
	s.t.Helper()

	operation, ok := s.operations[normalizeContractPath(request.route)][strings.ToLower(request.method)]
	require.True(s.t, ok, "contracts/openapi.yaml declares no %s %s", request.method, request.route)
	require.NotEmpty(s.t, operation, "%s %s declares no operationId", request.method, request.route)

	path := request.route
	for _, parameter := range contractPathParameter.FindAllString(path, -1) {
		value, provided := request.values[strings.Trim(parameter, "{}")]
		require.True(s.t, provided, "%s %s: no value for %s", request.method, request.route, parameter)
		path = strings.ReplaceAll(path, parameter, value)
	}
	require.NotContains(s.t, path, "{", "%s %s: unsubstituted parameter", request.method, request.route)
	if len(request.query) > 0 {
		query := url.Values{}
		for name, value := range request.query {
			query.Set(name, value)
		}
		path += "?" + query.Encode()
	}

	var reader *bytes.Reader
	switch {
	case request.rawBody != nil:
		reader = bytes.NewReader(request.rawBody)
	case request.body != nil:
		encoded, err := json.Marshal(request.body)
		require.NoError(s.t, err)
		reader = bytes.NewReader(encoded)
	default:
		reader = bytes.NewReader(nil)
	}
	httpRequest := httptest.NewRequest(request.method, path, reader)
	if request.body != nil {
		httpRequest.Header.Set("Content-Type", "application/json")
	}
	if request.auth {
		httpRequest.Header.Set("Authorization", "Bearer test-token")
	}
	for name, value := range request.header {
		httpRequest.Header.Set(name, value)
	}
	recorder := httptest.NewRecorder()
	s.handler.ServeHTTP(recorder, httpRequest)

	require.Equal(s.t, request.status, recorder.Code,
		"%s %s answered %d: %s", request.method, path, recorder.Code, recorder.Body.String())

	var decoded any
	require.NoError(s.t, json.Unmarshal(recorder.Body.Bytes(), &decoded))

	// Envelope.data is optional in the contract, so tsc cannot catch a handler that
	// stops sending it — and a sample without it would still satisfy the declared
	// type. Every success answer is required to carry one.
	if request.status >= 200 && request.status < 300 {
		envelope, isObject := decoded.(map[string]any)
		require.True(s.t, isObject, "%s %s: success body is not an object", request.method, path)
		require.Contains(s.t, envelope, "data", "%s %s: success body carries no data", request.method, path)
	}

	s.compare(operation, request.status, recorder.Body.Bytes())
	return recorder
}

func (s *contractSamples) compare(operation string, status int, body []byte) {
	s.t.Helper()
	name := fmt.Sprintf("%s-%d.json", operation, status)
	path := filepath.Join(contractSampleDirectory, name)

	// A duplicate would silently replace the first sample and hide an assertion.
	require.NotContains(s.t, s.seen, name, "%s was recorded twice", name)

	var decoded any
	require.NoError(s.t, json.Unmarshal(body, &decoded))
	normalized := s.volatile.normalize(decoded)

	// No HTML escaping: a sample is read by people, and "\u003chost-path\u003e" is
	// noise in a diff.
	var encoded bytes.Buffer
	encoder := json.NewEncoder(&encoded)
	encoder.SetEscapeHTML(false)
	encoder.SetIndent("", "  ")
	require.NoError(s.t, encoder.Encode(normalized))
	pretty := encoded.Bytes()

	if os.Getenv(contractSampleUpdateEnv) == "1" {
		// Rewriting tracked files must not be possible from a job that is supposed
		// to be checking them; the same reasoning as ENNOTE_REQUIRE_BWRAP in CI.
		require.Empty(s.t, os.Getenv("CI"), "refusing to rewrite contract samples in CI")
		require.NoError(s.t, os.MkdirAll(filepath.Dir(path), 0o755))
		require.NoError(s.t, os.WriteFile(path, pretty, 0o644))
	} else {
		expected, err := os.ReadFile(path)
		if errors.Is(err, os.ErrNotExist) {
			s.t.Fatalf("%s is missing; regenerate with %s=1 go test ./internal/api/ -run TestContractSamples",
				path, contractSampleUpdateEnv)
		}
		require.NoError(s.t, err)
		if !bytes.Equal(expected, pretty) {
			s.t.Fatalf("%s changed.\n%s\nIf that is intended, regenerate with %s=1 and update the contract if the shape moved.",
				path, describeDifference(expected, pretty), contractSampleUpdateEnv)
		}
	}
	s.seen[name] = struct{}{}
}

// assertNoOrphans fails on a stored sample this run did not produce, so a removed
// operation cannot leave a stale assertion behind that still type-checks against
// the contract.
func (s *contractSamples) assertNoOrphans() {
	s.t.Helper()
	entries, err := os.ReadDir(contractSampleDirectory)
	if errors.Is(err, os.ErrNotExist) {
		// Every record above would already have failed on its missing file.
		require.NotEmpty(s.t, s.seen, "no samples were recorded")
		return
	}
	require.NoError(s.t, err)
	var orphans []string
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		if _, ok := s.seen[entry.Name()]; !ok {
			orphans = append(orphans, entry.Name())
		}
	}
	sort.Strings(orphans)
	require.Empty(s.t, orphans,
		"these samples were not produced by this run; delete them or restore the operation they belong to")
}

// describeDifference names the first JSON path whose value differs, so the CI log
// says why a sample moved instead of printing two files side by side.
func describeDifference(expected, actual []byte) string {
	var want, got any
	if err := json.Unmarshal(expected, &want); err != nil {
		return "the stored sample is not JSON anymore"
	}
	if err := json.Unmarshal(actual, &got); err != nil {
		return "the new answer is not JSON"
	}
	if difference := firstDifference("", want, got); difference != "" {
		return difference
	}
	// The trees agree, so only formatting moved.
	return "the values are identical; only the file formatting differs"
}

func firstDifference(path string, want, got any) string {
	switch wanted := want.(type) {
	case map[string]any:
		supplied, ok := got.(map[string]any)
		if !ok {
			return fmt.Sprintf("%s: stored a JSON object, answered %T", pathOrRoot(path), got)
		}
		for _, key := range sortedKeys(wanted) {
			if _, present := supplied[key]; !present {
				return fmt.Sprintf("%s: the stored sample has it, the answer does not", joinPath(path, key))
			}
		}
		for _, key := range sortedKeys(supplied) {
			if _, present := wanted[key]; !present {
				return fmt.Sprintf("%s: the answer has it, the stored sample does not", joinPath(path, key))
			}
		}
		for _, key := range sortedKeys(wanted) {
			if difference := firstDifference(joinPath(path, key), wanted[key], supplied[key]); difference != "" {
				return difference
			}
		}
		return ""
	case []any:
		supplied, ok := got.([]any)
		if !ok {
			return fmt.Sprintf("%s: stored a JSON array, answered %T", pathOrRoot(path), got)
		}
		if len(wanted) != len(supplied) {
			return fmt.Sprintf("%s: stored %d element(s), answered %d", pathOrRoot(path), len(wanted), len(supplied))
		}
		for index := range wanted {
			if difference := firstDifference(joinPath(path, strconv.Itoa(index)), wanted[index], supplied[index]); difference != "" {
				return difference
			}
		}
		return ""
	default:
		if want != got {
			return fmt.Sprintf("%s: stored %v, answered %v", pathOrRoot(path), want, got)
		}
		return ""
	}
}

func sortedKeys(values map[string]any) []string {
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

func joinPath(path, key string) string {
	if path == "" {
		return "." + key
	}
	return path + "." + key
}

func pathOrRoot(path string) string {
	if path == "" {
		return "."
	}
	return path
}

var (
	volatileUUID      = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)
	volatileTimestamp = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}`)
	volatileHex       = regexp.MustCompile(`^[0-9a-f]{16,64}$`)
	// volatileVersionID matches materialized MCP version ids ("<profileUUID>@v000001").
	// Graph revision ids like "qc-sample@v000001" carry a stable slug, not a UUID,
	// and are deliberately left alone.
	volatileVersionID = regexp.MustCompile(`^([0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12})(@v\d{6})$`)
)

// normalizer replaces volatile values — identifiers, timestamps, digests and the
// fixture's own paths — with stable stand-ins, otherwise every run would diff.
//
// Each distinct value gets its own numbered stand-in, and equal values keep
// sharing one: that is what preserves the structure the sample exists to show. A
// handler that fills rootRunId from sessionId is a diff here, where a single
// catch-all placeholder would have hidden it. The rules are narrow — a string that
// is not a UUID, an RFC 3339 timestamp, a long lowercase hex digest or a path under
// the temp root is left alone — so an enum value still shows up if it changes.
type normalizer struct {
	uuids      map[string]string
	timestamps map[string]string
	digests    map[string]string
	// roots are the fixture's own directories, registered by the test that created
	// them: a path under os.TempDir() carries a random directory name, so it can
	// only be replaced by prefix, not by pattern.
	roots map[string]string
}

func (n *normalizer) normalize(value any) any {
	switch typed := value.(type) {
	case map[string]any:
		// Map order is random; sort so the numbering is reproducible.
		for _, key := range sortedKeys(typed) {
			typed[key] = n.normalize(typed[key])
		}
		return typed
	case []any:
		for index, nested := range typed {
			typed[index] = n.normalize(nested)
		}
		return typed
	case string:
		return n.normalizeString(typed)
	default:
		return value
	}
}

// contractSampleEpoch anchors normalised timestamps so relative order survives.
var contractSampleEpoch = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

func (n *normalizer) normalizeString(value string) string {
	switch {
	case volatileVersionID.MatchString(value):
		parts := volatileVersionID.FindStringSubmatch(value)
		return remember(n.uuids, parts[1], func(index int) string {
			return fmt.Sprintf("00000000-0000-0000-0000-%012d", index)
		}) + parts[2]
	case volatileUUID.MatchString(value):
		return remember(n.uuids, value, func(index int) string {
			return fmt.Sprintf("00000000-0000-0000-0000-%012d", index)
		})
	case volatileTimestamp.MatchString(value):
		return remember(n.timestamps, value, func(index int) string {
			return contractSampleEpoch.Add(time.Duration(index-1) * time.Second).Format(time.RFC3339)
		})
	case volatileHex.MatchString(value):
		return remember(n.digests, value, func(index int) string {
			return strings.Repeat("0", len(value)-4) + fmt.Sprintf("%04d", index)
		})
	}
	for root, standIn := range n.roots {
		if strings.HasPrefix(value, root+string(os.PathSeparator)) {
			return standIn + strings.TrimPrefix(value, root)
		}
	}
	if strings.HasPrefix(value, os.TempDir()+string(os.PathSeparator)) {
		return "<temp-path>"
	}
	return value
}

// remember hands one stable stand-in to each distinct value and back to every
// repeat of it, which is what keeps equality visible in the sample.
func remember(existing map[string]string, value string, standIn func(index int) string) string {
	if replaced, ok := existing[value]; ok {
		return replaced
	}
	replacement := standIn(len(existing) + 1)
	existing[value] = replacement
	return replacement
}

// TestContractSamples is the Go half of the response-shape guard. It drives a
// representative set of routes through the real mux, so a sample is the shape a
// client parses, not a second rendering of the domain structs. It is re-encoded
// before it is stored — keys sorted, HTML not escaped — so the file is readable and
// the comparison is about structure, not byte order.
func TestContractSamples(t *testing.T) {
	server, handler := setupServer(t, &fakeController{})
	// The identity the runtime endpoint reports; empty is not a legal instance id,
	// and a sample has to be a legal answer.
	server.InstanceID = "contract-sample"
	// The workspace path is the fixture's, and its random directory name would
	// diff on every run. It lives inside the fixture's host root because project
	// creation shares the host picker's confinement.
	hostPath := hostWorkspace(t, server, "contract-workspace")

	// The Authoring surface (Heroes, Graphs) reads the file-native source store, so
	// the fixture needs one before those routes can answer at all.
	server.GlobalSources = &globalsource.Store{HomeDir: t.TempDir()}
	// One Skill with a Hero binding and one without: the sample pins both the
	// boolean and the array (a nil slice would encode as null and tsc would not
	// catch it — the contract says array).
	skillRoot := t.TempDir()
	for _, id := range []string{"contract-skill", "hero-bound-skill"} {
		dir := filepath.Join(skillRoot, id)
		require.NoError(t, os.MkdirAll(dir, 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(dir, "SKILL.md"),
			[]byte("---\nname: "+id+"\ndescription: fixture.\n---\n\nbody\n"), 0o644))
	}
	server.Skills = &skillsmgmt.Service{UserRoot: skillRoot, HomeDir: t.TempDir()}
	// The trust grant pins the workspace config, so the fixture needs a trust
	// store and a config file to pin a non-empty digest.
	trustStore, err := workspace.NewTrustStore(t.TempDir())
	require.NoError(t, err)
	server.Trust = trustStore
	require.NoError(t, os.MkdirAll(filepath.Join(hostPath, ".ennote"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(hostPath, ".ennote", "config.json"),
		[]byte(`{"hooks":[],"toolPolicyPatch":null}`), 0o644))

	samples := &contractSamples{
		t:          t,
		handler:    handler,
		operations: contractOperations(t),
		seen:       map[string]struct{}{},
		volatile: normalizer{
			uuids:      map[string]string{},
			timestamps: map[string]string{},
			digests:    map[string]string{},
			roots:      map[string]string{hostPath: "<host-path>"},
		},
	}

	samples.record(contractSampleRequest{method: http.MethodGet, route: "/v1/health/live", status: http.StatusOK})
	samples.record(contractSampleRequest{method: http.MethodGet, route: "/v1/health/ready", status: http.StatusOK})
	samples.record(contractSampleRequest{method: http.MethodGet, route: "/v1/runtime", auth: true, status: http.StatusOK})
	// The rejection is its own shape: the error envelope is what every client
	// branch that fails has to parse.
	samples.record(contractSampleRequest{method: http.MethodGet, route: "/v1/runtime", status: http.StatusUnauthorized})

	samples.record(contractSampleRequest{method: http.MethodGet, route: "/v1/projects", auth: true, status: http.StatusOK})

	createdProject := samples.record(contractSampleRequest{
		method: http.MethodPost, route: "/v1/projects", auth: true, status: http.StatusCreated,
		body: map[string]any{"name": "contract", "description": "samples", "hostPath": hostPath},
	})
	var project struct {
		Project domain.Project `json:"project"`
	}
	decodeData(t, createdProject, &project)
	require.NotEmpty(t, project.Project.ID)
	projectRoute := map[string]string{"projectID": project.Project.ID}

	samples.record(contractSampleRequest{
		method: http.MethodGet, route: "/v1/projects/{projectID}/sessions", auth: true,
		values: projectRoute, status: http.StatusOK,
	})

	// The workspace write endpoints: the first handlers that change user files
	// without a tool call behind them, so their answers get the same type check as
	// everything else. `deleteProjectFileEntry` answers 204 with no body, which no
	// sample can describe — there is no shape to check.
	samples.record(contractSampleRequest{
		method: http.MethodPost, route: "/v1/projects/{projectID}/files/create", auth: true,
		values: projectRoute, status: http.StatusCreated,
		body: map[string]any{"path": "/workspace/sample.txt", "kind": "file", "content": "sampled"},
	})
	samples.record(contractSampleRequest{
		method: http.MethodPost, route: "/v1/projects/{projectID}/files/move", auth: true,
		values: projectRoute, status: http.StatusOK,
		body: map[string]any{"from": "/workspace/sample.txt", "to": "/workspace/renamed.txt"},
	})

	// The trust grant: the only production entry to TrustStore.Trust, answering
	// the pinned config digest the operator reads back.
	samples.record(contractSampleRequest{
		method: http.MethodPost, route: "/v1/projects/{projectID}/workspace/trust", auth: true,
		values: projectRoute, status: http.StatusOK,
	})

	// Authoring surfaces: a Portable Hero document and the Graph draft it can be
	// referenced from. Both are the largest hand-shaped JSON the Worker answers
	// outside chat, and neither had a sample.
	heroDocument := map[string]any{
		"schemaVersion": 1, "handle": "reviewer", "name": "Reviewer",
		"description": "reviews", "positioning": "review", "icon": "user", "color": "blue",
		"model": map[string]any{
			"ref": "anthropic/claude-sonnet-4", "thinkingEffort": "default", "fallbacks": []string{},
		},
		"skills":            []any{},
		"authority":         "read_only",
		"permissionCeiling": "ask",
		"allowedTools":      []string{},
		"context": map[string]any{
			"defaultMode": "room", "allowedModes": []string{"room", "task_only"},
		},
		"delegation": map[string]any{
			"admission": "auto_within_budget", "allowedCallerKinds": []string{"host"},
			"allowedStrategies": []string{"single"}, "maxInvocationsPerParentRun": 1,
			"maxConcurrentInstances": 1,
			"budgetCeiling": map[string]any{
				"maxModelCalls": 4, "maxToolCalls": 16, "maxTotalTokens": 20000,
				"maxOutputTokens": 4000, "maxCostUsdMicros": 0, "maxWallTimeMs": 120000,
			},
		},
		"outputContract": "text-v1", "maxLoopIterations": 8,
		"prompt": "You review a diff and report what is wrong with it.",
	}
	createdHero := samples.record(contractSampleRequest{
		method: http.MethodPost, route: "/v1/global-heroes", auth: true,
		body: map[string]any{"document": heroDocument}, status: http.StatusCreated,
	})
	var heroDetail struct {
		Digest string `json:"digest"`
	}
	decodeData(t, createdHero, &heroDetail)
	samples.record(contractSampleRequest{
		method: http.MethodGet, route: "/v1/global-heroes", auth: true, status: http.StatusOK,
	})
	samples.record(contractSampleRequest{
		method: http.MethodGet, route: "/v1/global-heroes/{heroID}", auth: true,
		values: map[string]string{"heroID": "reviewer"}, status: http.StatusOK,
	})
	// Kill switch: the default state (no control entry) and one actual flip.
	// Neither response carries an id or timestamp stand-in, so recording them
	// here does not renumber the samples below.
	samples.record(contractSampleRequest{
		method: http.MethodGet, route: "/v1/global-heroes/{heroID}/delegation", auth: true,
		values: map[string]string{"heroID": "reviewer"}, status: http.StatusOK,
	})
	samples.record(contractSampleRequest{
		method: http.MethodPost, route: "/v1/global-heroes/{heroID}/delegation", auth: true,
		values: map[string]string{"heroID": "reviewer"},
		body:   map[string]any{"enabled": false}, status: http.StatusOK,
	})
	createdGraph := samples.record(contractSampleRequest{
		method: http.MethodPost, route: "/v1/graphs", auth: true,
		body: map[string]any{"id": "qc", "name": "QC"}, status: http.StatusCreated,
	})
	var graphDetail struct {
		Digest string `json:"digest"`
	}
	decodeData(t, createdGraph, &graphDetail)
	// Recorded after the create: an empty array would validate no element type, so
	// the summary shape would stay unverified in the one sample that shows it.
	samples.record(contractSampleRequest{
		method: http.MethodGet, route: "/v1/graphs", auth: true, status: http.StatusOK,
	})
	createdSession := samples.record(contractSampleRequest{
		method: http.MethodPost, route: "/v1/projects/{projectID}/sessions", auth: true,
		values: projectRoute, body: map[string]any{"title": "contract"}, status: http.StatusCreated,
	})
	var session domain.Session
	decodeData(t, createdSession, &session)
	require.NotEmpty(t, session.ID)
	sessionRoute := map[string]string{"sessionID": session.ID}

	// The turn comes before the message page: a session with no turn has no
	// messages, and an empty array validates every element type by not having any.
	turnResponse := samples.record(contractSampleRequest{
		method: http.MethodPost, route: "/v1/sessions/{sessionID}/turns", auth: true,
		values: sessionRoute, body: map[string]any{"text": "hello"},
		header: map[string]string{"Idempotency-Key": "contract-sample-turn"},
		status: http.StatusAccepted,
	})
	var submission domain.TurnSubmission
	decodeData(t, turnResponse, &submission)
	require.NotEmpty(t, submission.Run.ID)

	samples.record(contractSampleRequest{
		method: http.MethodGet, route: "/v1/sessions/{sessionID}/messages", auth: true,
		values: sessionRoute, status: http.StatusOK,
	})
	samples.record(contractSampleRequest{
		method: http.MethodGet, route: "/v1/sessions/{sessionID}/compactions", auth: true,
		values: sessionRoute, status: http.StatusOK,
	})

	runRoute := map[string]string{"runID": submission.Run.ID}
	samples.record(contractSampleRequest{
		method: http.MethodGet, route: "/v1/runs/{runID}", auth: true, values: runRoute, status: http.StatusOK,
	})
	samples.record(contractSampleRequest{
		method: http.MethodGet, route: "/v1/runs/{runID}", auth: true,
		values: map[string]string{"runID": "00000000-0000-0000-0000-000000000000"},
		status: http.StatusNotFound,
	})
	// Recorded after the turn: the submitted Run is queued, so both answers carry a
	// real element rather than an empty array that validates nothing.
	samples.record(contractSampleRequest{
		method: http.MethodGet, route: "/v1/sessions/{sessionID}/active-run", auth: true,
		values: sessionRoute, status: http.StatusOK,
	})
	samples.record(contractSampleRequest{
		method: http.MethodGet, route: "/v1/projects/{projectID}/active-runs", auth: true,
		values: projectRoute, status: http.StatusOK,
	})

	// Recorded last: the invocation below leaves a second queued Run behind, and
	// `active-runs` answers in row order, so it has to be sampled before the
	// session that owns that Run exists.
	// The two operations this branch's capability rides on had no sample, which is
	// why a renamed field (`perHero`) and a null array (`boundBy`) slipped through.
	// The invocation gets its own session: the turn above left a queued Run behind,
	// and a second submission on a busy session answers 409.
	invocationSession := request(t, handler, http.MethodPost,
		"/v1/projects/"+project.Project.ID+"/sessions",
		map[string]any{"title": "contract invocation"}, true)
	require.Equal(t, http.StatusCreated, invocationSession.Code, invocationSession.Body.String())
	var invocationSessionBody struct {
		ID string `json:"id"`
	}
	decodeData(t, invocationSession, &invocationSessionBody)
	samples.record(contractSampleRequest{
		method: http.MethodPost, route: "/v1/sessions/{sessionID}/invocations", auth: true,
		values: map[string]string{"sessionID": invocationSessionBody.ID},
		body:   map[string]any{"text": "hello hero", "target": map[string]any{"kind": "host"}},
		header: map[string]string{"Idempotency-Key": "contract-sample-invocation"},
		status: http.StatusAccepted,
	})
	samples.record(contractSampleRequest{
		method: http.MethodGet, route: "/v1/skills", auth: true, status: http.StatusOK,
	})

	// The artifact routes had no sample at all, which is why adding a kind to
	// `Artifact.kind` could have shipped with nothing verifying the shape it is
	// returned in. Recorded after the message page because the artifact carries no
	// message id, so it cannot change what that page answered.
	//
	// The row is seeded through the same scope the middleware builds for a session
	// route (per-Session database and per-Session artifact root) rather than through
	// `server.Artifacts`: that service is bound to whichever Session setupServer
	// opened, and an artifact written there is invisible to this Session's routes.
	sessionDB, err := server.SessionStores.OpenSession(context.Background(), session.ID)
	require.NoError(t, err)
	sessionPath, err := server.SessionStores.SessionPath(session.ID)
	require.NoError(t, err)
	storedWidget, err := server.Artifacts.ForScope(sessionDB, filepath.Join(sessionPath, "artifacts")).Store(
		context.Background(), artifacts.PublishInput{
			ProjectID: project.Project.ID, SessionID: session.ID, Name: "canvas.html",
			SourceKind: "workspace_publish", RetentionClass: "project", Kind: domain.ArtifactKindWidget,
		}, strings.NewReader("<!doctype html><svg viewBox=\"0 0 10 10\"><circle cx=\"5\" cy=\"5\" r=\"4\"/></svg>"))
	require.NoError(t, err)
	samples.record(contractSampleRequest{
		method: http.MethodGet, route: "/v1/sessions/{sessionID}/artifacts/{artifactID}", auth: true,
		values: map[string]string{"sessionID": session.ID, "artifactID": storedWidget.ID},
		status: http.StatusOK,
	})

	// `previewArtifact` declares 200 as JSON for two kinds — `TablePreview` and
	// `TextPreview` — and as bytes or sanitized HTML for the rest. Neither JSON
	// shape had a sample, so `sheets`/`sheet`, the two limits and the truncation
	// flags were never checked against the type the contract promises.
	//
	// One record can pin one branch: the sample is named after the operation and the
	// status, not the kind that produced the body, so `previewArtifact-200.json` is a
	// single artifact. The XLSX answer is the widest one — `sheets` and `sheet` are
	// `omitempty` in TablePreview and only a workbook populates them — so the sample
	// is a workbook with two worksheets rather than a CSV. The TextPreview branch
	// (`text`, `truncated`) is therefore still uncovered; the declared `oneOf` means
	// tsc accepts either member at this status — and, because both members are closed
	// objects rather than exhaustively discriminated, it also accepts a mixture — so
	// no single sample can prove the branch chosen. `truncatedRows` is covered only as
	// `false`: `true` needs 101 rows, which is a fixture dump rather than a shape.
	// `truncatedColumns` could be covered cheaply (31 columns) and is not, deliberately
	// — a wide workbook would stop being the shape an ordinary preview answers with.
	//
	// The worksheet is not chosen through `?sheet=`: the helper resolves the
	// operation from the route as the contract spells it, and a query string in that
	// string would stop resolving. The default worksheet fills both fields anyway,
	// so the query parameter stays what it is — behaviour pinned by
	// TestServicePreviewsCSVTSVAndXLSX, not by a shape sample.
	//
	// Recorded after `getArtifact`, like every addition before it: the normaliser
	// numbers its stand-ins in encounter order, so an artifact seeded earlier would
	// renumber the ids of the samples recorded after it and turn one added sample
	// into a diff across the directory.
	workbook := excelize.NewFile()
	defer func() { _ = workbook.Close() }()
	firstSheet := workbook.GetSheetName(0)
	require.NoError(t, workbook.SetSheetName(firstSheet, "summary"))
	for _, cell := range []struct {
		at    string
		value any
	}{{"A1", "gene"}, {"B1", "value"}, {"A2", "TP53"}, {"B2", 7}} {
		require.NoError(t, workbook.SetCellValue("summary", cell.at, cell.value))
	}
	_, err = workbook.NewSheet("details")
	require.NoError(t, err)
	require.NoError(t, workbook.SetCellValue("details", "A1", "sample"))
	require.NoError(t, workbook.SetCellValue("details", "A2", "S1"))
	var encodedWorkbook bytes.Buffer
	require.NoError(t, workbook.Write(&encodedWorkbook))
	storedWorkbook, err := server.Artifacts.ForScope(sessionDB, filepath.Join(sessionPath, "artifacts")).Store(
		context.Background(), artifacts.PublishInput{
			ProjectID: project.Project.ID, SessionID: session.ID, Name: "results.xlsx",
			SourceKind: "workspace_publish", RetentionClass: "project", Kind: domain.ArtifactKindTable,
		}, bytes.NewReader(encodedWorkbook.Bytes()))
	require.NoError(t, err)
	samples.record(contractSampleRequest{
		method: http.MethodGet, route: "/v1/sessions/{sessionID}/artifacts/{artifactID}/preview", auth: true,
		values: map[string]string{"sessionID": session.ID, "artifactID": storedWorkbook.ID},
		status: http.StatusOK,
	})

	// The pin surface: two verbs that write `pinnedAt` and one Project-scoped read
	// that merges the pinned sets of every Session. All three shapes are new, and
	// `pinnedAt` is the first optional field on `Artifact`, so the samples are what
	// proves the field is present after a pin, absent (not null) after an unpin, and
	// inside the array element of the canvas list.
	//
	// Recorded last, after `previewArtifact`, for the same reason every addition
	// before it was: the normaliser numbers its stand-ins in encounter order, so a
	// new id or timestamp introduced earlier would renumber the ids of every sample
	// recorded after it and turn these three files into a diff across the directory.
	//
	// The order among the three is load-bearing too. Pin first, so the timestamp gets
	// its number in the pin sample and the list reuses it; then the list, which has
	// to contain an element because an empty array validates no element type; then
	// the unpin, which is the only sample that can show the field gone. The Session
	// is left unpinned afterward, so the fixture ends in the state it started in.
	pinRoute := map[string]string{"sessionID": session.ID, "artifactID": storedWidget.ID}
	samples.record(contractSampleRequest{
		method: http.MethodPost, route: "/v1/sessions/{sessionID}/artifacts/{artifactID}/pin", auth: true,
		values: pinRoute, status: http.StatusOK,
	})
	samples.record(contractSampleRequest{
		method: http.MethodGet, route: "/v1/projects/{projectID}/pinned-artifacts", auth: true,
		values: projectRoute, status: http.StatusOK,
	})
	samples.record(contractSampleRequest{
		method: http.MethodDelete, route: "/v1/sessions/{sessionID}/artifacts/{artifactID}/pin", auth: true,
		values: pinRoute, status: http.StatusOK,
	})

	// The 503 answer for the canvas: every Session of a non-empty Project failing
	// to open is fail-closed, not an empty 200. It is recorded after the artifact
	// samples so its normaliser stand-ins do not renumber their ids. The
	// two Sessions the fixture created in this Project are both corrupted, and the
	// manager's open handles are dropped so the next read re-opens (and re-verifies)
	// them; the project list cache was already primed by the 200 sample above.
	// The originals are restored right after the sample: the R1 batch at the end
	// of the test reads these Sessions again.
	manifestBackups := map[string][]byte{}
	for _, id := range []string{session.ID, invocationSessionBody.ID} {
		path, err := server.SessionStores.SessionPath(id)
		require.NoError(t, err)
		contents, err := os.ReadFile(filepath.Join(path, "session.json"))
		require.NoError(t, err)
		manifestBackups[id] = contents
	}
	require.NoError(t, server.SessionStores.Close())
	corruptSessionManifest(t, server, session.ID)
	corruptSessionManifest(t, server, invocationSessionBody.ID)
	samples.record(contractSampleRequest{
		method: http.MethodGet, route: "/v1/projects/{projectID}/pinned-artifacts", auth: true,
		values: projectRoute, status: http.StatusServiceUnavailable,
	})
	for id, contents := range manifestBackups {
		path, err := server.SessionStores.SessionPath(id)
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(filepath.Join(path, "session.json"), contents, 0o600))
	}

	// The Graph version and Hero publish responses had no sample, which is why the
	// contract could still point `publishGraph`/`listGraphVersions` at
	// `AgentFlowVersion` and `publishGlobalHero` at a bare `Envelope` while the
	// handlers answered `ImmutableFileRevision` and `{heroId, revision, version}`.
	// These additions pin those shapes, reusing the "reviewer" Hero and "qc" Graph
	// created above so their digests line up with the samples already recorded.
	//
	// Publish validation resolves the Hero's model through the live catalog, so the
	// fixture must contain the "anthropic/claude-sonnet-4" reference the reviewer
	// Hero declares. A sample pins the response shape, not the validation
	// behaviour, but the publish still has to succeed to record the 201.
	_, err = server.Models.Files.CreateProvider(context.Background(), fileconfig.CreateProviderInput{
		Key: "anthropic", Name: "Anthropic", ProviderType: domain.ProviderOpenAICompatible,
		BaseURL: "https://anthropic.test/v1", APIKey: "sk-contract",
	})
	require.NoError(t, err)
	_, err = server.Models.Files.CreateModel(context.Background(), fileconfig.CreateModelInput{
		ProviderID: "anthropic", ModelName: "claude-sonnet-4", ContextWindow: 32768, MaxOutputTokens: 4096,
		SupportsToolUse: true, ThinkingDialect: domain.ThinkingDialectNone,
		SupportedThinkingEfforts: []domain.ThinkingEffort{domain.ThinkingDefault},
	})
	require.NoError(t, err)

	// Recorded last, for the same reason every addition above was: the normaliser
	// numbers its stand-ins in encounter order, so an id or timestamp introduced
	// earlier would renumber the samples recorded after it. The Hero update and
	// publish come before the Graph update, publish and list to mirror the order
	// the two objects were created in.
	samples.record(contractSampleRequest{
		method: http.MethodPatch, route: "/v1/global-heroes/{heroID}", auth: true,
		values: map[string]string{"heroID": "reviewer"},
		body:   map[string]any{"expectedDigest": heroDetail.Digest, "document": heroDocument},
		status: http.StatusOK,
	})
	samples.record(contractSampleRequest{
		method: http.MethodPost, route: "/v1/global-heroes/{heroID}/publish", auth: true,
		values: map[string]string{"heroID": "reviewer"}, status: http.StatusCreated,
	})
	// Export serves the stored bytes of the revision just published; the digest
	// is a normalised stand-in, the source is the deterministic fixture file.
	samples.record(contractSampleRequest{
		method: http.MethodGet, route: "/v1/global-heroes/{heroID}/versions/{revisionID}/source", auth: true,
		values: map[string]string{"heroID": "reviewer", "revisionID": "v000001"}, status: http.StatusOK,
	})
	samples.record(contractSampleRequest{
		method: http.MethodPatch, route: "/v1/graphs/{graphID}", auth: true,
		values: map[string]string{"graphID": "qc"},
		body: map[string]any{
			"expectedDigest": graphDetail.Digest,
			"task": map[string]any{
				"id": "qc-check",
				"value": map[string]any{
					"hero": "local/qc-check", "goal": "Review the QC report.",
				},
			},
			// The Add Task shape: the Task and the Graph-private Hero it references
			// are created in one write, so the reference can never dangle.
			"localHero": map[string]any{
				"schemaVersion": 1, "handle": "qc-check", "name": "QC check",
				"description": "checks QC", "positioning": "qc", "icon": "user", "color": "blue",
				"model": map[string]any{
					"ref": "anthropic/claude-sonnet-4", "thinkingEffort": "default", "fallbacks": []string{},
				},
				"skills":            []any{},
				"authority":         "read_only",
				"permissionCeiling": "ask",
				"allowedTools":      []string{},
				"context": map[string]any{
					"defaultMode": "task_only", "allowedModes": []string{"task_only"},
				},
				"delegation": map[string]any{
					"admission": "auto_within_budget", "allowedCallerKinds": []string{"host"},
					"allowedStrategies": []string{"single"}, "maxInvocationsPerParentRun": 1,
					"maxConcurrentInstances": 1,
					"budgetCeiling": map[string]any{
						"maxModelCalls": 4, "maxToolCalls": 16, "maxTotalTokens": 20000,
						"maxOutputTokens": 4000, "maxCostUsdMicros": 0, "maxWallTimeMs": 120000,
					},
				},
				"outputContract": "text-v1", "maxLoopIterations": 8,
				"prompt": "Check the QC report and submit a verdict.",
			},
		},
		status: http.StatusOK,
	})
	samples.record(contractSampleRequest{
		method: http.MethodPost, route: "/v1/graphs/{graphID}/publish", auth: true,
		values: map[string]string{"graphID": "qc"}, status: http.StatusCreated,
	})
	samples.record(contractSampleRequest{
		method: http.MethodGet, route: "/v1/graphs/{graphID}/versions", auth: true,
		values: map[string]string{"graphID": "qc"}, status: http.StatusOK,
	})

	// The Graph Run shape: `RunAgentFlowNode.acceptance` / `acceptanceVerdict` and
	// the run-level `acceptance` summary had no sample at all, so a renamed field
	// or a summary that began counting undeclared tasks was invisible.
	//
	// Both answers come from one seeded run, because a sample is named after
	// (operation, status) and a second `getSessionGraphRun-200.json` is not
	// expressible. The run therefore carries every bucket at once: a task whose
	// clause holds, one that is only unverified, one that does not hold, one that
	// declared a clause and was never evaluated (counts in `total` only) and one
	// that declared nothing (never counted).
	//
	// Seeded row by row rather than driven through `runGraph`: the sample pins the
	// shape the handlers answer, and a real Graph Run needs a published Hero, a
	// Graph revision and a project binding that have nothing to do with the shape.
	// Recorded last, for the same reason every addition before it was: the
	// normaliser numbers its stand-ins in encounter order. The Session is a fresh
	// one because the 503 sample above closed the manager's handles and corrupted
	// the two manifests it had to corrupt.
	graphSession, err := server.SessionStores.Create(context.Background(),
		domain.CreateSessionInput{ProjectID: project.Project.ID, Title: "contract graph run"})
	require.NoError(t, err)
	graphSessionDB, err := server.SessionStores.OpenSession(context.Background(), graphSession.ID)
	require.NoError(t, err)
	const sampleGraphRunID = "2f7c1e5a-8d3b-4a1f-9c6e-5b0d7f2a4c31"
	const sampleGraphTime = "2026-11-15T00:00:00Z"
	_, err = graphSessionDB.Exec(`INSERT INTO run_agent_flow
		(run_id,session_id,project_id,flow_version_id,manifest_digest,inputs_json,state,
		 total_tokens_used,terminal_reason,created_at,updated_at,finished_at,definition_json,config_digest)
		VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		sampleGraphRunID, graphSession.ID, project.Project.ID, "qc-sample@v000001",
		"4b1d0a7c9e2f3568", `{"inputs":{},"vars":{}}`, "failed", 4200,
		"task \"report\" acceptance_failed", sampleGraphTime, sampleGraphTime, sampleGraphTime, "{}",
		"sha256:"+strings.Repeat("0", 64))
	require.NoError(t, err)
	for _, node := range []struct {
		index      int
		handle     string
		state      string
		errorCode  any
		outputRef  any
		acceptance string
		verdict    string
		// The node row also carries the frozen scheduling class, the child set
		// and the durable scheduling facts (attempts/optional); the contract
		// declares them, so at least one sample must show them or tsc never sees
		// the shape.
		readOnly    int
		writesJSON  string
		childRunIDs string
		attempts    int
		optional    int
		// A running writer still claims its isolated worktree; the contract
		// declares the field, so one sample must show its shape.
		worktreeJSON string
	}{
		{index: 0, handle: "collect", state: "completed", readOnly: 1,
			acceptance: `[{"check":"csv-columns","file":"outputs/qc.csv","columns":["sample","reads","dup_rate"]}]`,
			verdict:    `{"result":"holds","checks":[{"check":"csv-columns","verdict":"holds"}]}`},
		{index: 1, handle: "validate", state: "completed",
			acceptance: `[{"check":"json-valid","file":"outputs/qc.json"}]`,
			verdict:    `{"result":"unverified","checks":[{"check":"json-valid","verdict":"unverified","code":"evidence_timeout","detail":"evidence evaluation exceeded its deadline"}]}`},
		{index: 2, handle: "report", state: "failed", errorCode: "acceptance_failed",
			outputRef:  `{"changedFiles":["outputs/report.md"]}`,
			acceptance: `[{"check":"non-empty","file":"outputs/report.md"}]`,
			verdict:    `{"result":"does_not_hold","checks":[{"check":"non-empty","verdict":"does_not_hold","code":"file_empty","detail":"\"outputs/report.md\" is empty"}]}`},
		{index: 3, handle: "audit", state: "running",
			acceptance:   `[{"check":"exists","file":"outputs/audit.log"}]`,
			worktreeJSON: `{"root":"/home/u/.ennote/runtime/worktrees/qc-sample/audit","branch":"ennote/qc-sample/audit/task","baseCommit":"1a2b3c4d5e6f7890"}`},
		{index: 4, handle: "summarize", state: "completed", acceptance: `[]`,
			writesJSON: `["outputs/report.md"]`, childRunIDs: `["child-a","child-b"]`,
			// The durable scheduling facts: this task spent two retries before it
			// succeeded and is declared optional.
			attempts: 2, optional: 1},
	} {
		writes := node.writesJSON
		if writes == "" {
			writes = "[]"
		}
		childRunIDs := node.childRunIDs
		if childRunIDs == "" {
			childRunIDs = "[]"
		}
		_, err = graphSessionDB.Exec(`INSERT INTO run_agent_flow_nodes
			(run_id,task_index,handle,terminal_state,error_code,output_ref,acceptance_json,acceptance_verdict,
			 read_only,writes_json,child_run_ids_json,created_at,finished_at,attempts,optional,worktree_json)
			VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			sampleGraphRunID, node.index, node.handle, node.state, node.errorCode, node.outputRef,
			node.acceptance, node.verdict, node.readOnly, writes, childRunIDs, sampleGraphTime, sampleGraphTime,
			node.attempts, node.optional, node.worktreeJSON)
		require.NoError(t, err)
	}
	// The same run is also a fork, so the detail sample pins inheritedUsage (the
	// copied ancestors' spend, read from the source run's child budget ledger) and
	// the list/detail samples pin the lineage fields. The source run and its two
	// completed ancestors' child budgets are seeded here; the fork's own nodes keep
	// their verdicts unflagged, so the acceptance summary above is unchanged.
	const sampleGraphParentID = "6c2e9a4f-1b7d-4c8e-a3f2-9d0b5e7c1a24"
	_, err = graphSessionDB.Exec(`INSERT INTO run_agent_flow
		(run_id,session_id,project_id,flow_version_id,manifest_digest,inputs_json,state,
		 total_tokens_used,created_at,updated_at,finished_at,definition_json,config_digest)
		VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		sampleGraphParentID, graphSession.ID, project.Project.ID, "qc-sample@v000001",
		"4b1d0a7c9e2f3568", `{"inputs":{},"vars":{}}`, "completed", 2300,
		sampleGraphTime, sampleGraphTime, sampleGraphTime, "{}", "sha256:"+strings.Repeat("0", 64))
	require.NoError(t, err)
	// A self-referencing delegated_agent anchor satisfies the agent_runs CHECK
	// (delegated_agent needs a parent_run_id) without seeding a turn/message; the
	// ancestor children below hang off it so their run_budgets rows have a valid FK.
	const sampleGraphAnchorID = "3b8f1c2e-9a4d-4e7b-8c1f-2a5d0e9b7c34"
	_, err = graphSessionDB.Exec(`INSERT INTO agent_runs (id,session_id,run_kind,parent_run_id,created_at)
		VALUES (?,?,?,?,?)`, sampleGraphAnchorID, graphSession.ID, "delegated_agent", sampleGraphAnchorID, sampleGraphTime)
	require.NoError(t, err)
	for _, ancestor := range []struct {
		index   int
		handle  string
		childID string
		tokens  int
	}{
		{index: 0, handle: "collect", childID: "qc-child-collect", tokens: 1500},
		{index: 1, handle: "validate", childID: "qc-child-validate", tokens: 800},
	} {
		_, err = graphSessionDB.Exec(`INSERT INTO run_agent_flow_nodes
			(run_id,task_index,handle,terminal_state,child_run_id,created_at,finished_at)
			VALUES (?,?,?,?,?,?,?)`,
			sampleGraphParentID, ancestor.index, ancestor.handle, "completed",
			ancestor.childID, sampleGraphTime, sampleGraphTime)
		require.NoError(t, err)
		_, err = graphSessionDB.Exec(`INSERT INTO agent_runs (id,session_id,run_kind,parent_run_id,created_at)
			VALUES (?,?,?,?,?)`, ancestor.childID, graphSession.ID, "delegated_agent", sampleGraphAnchorID, sampleGraphTime)
		require.NoError(t, err)
		_, err = graphSessionDB.Exec(`INSERT INTO run_budgets (run_id,reserved_at,consumed_tokens) VALUES (?,?,?)`,
			ancestor.childID, sampleGraphTime, ancestor.tokens)
		require.NoError(t, err)
	}
	_, err = graphSessionDB.Exec(`UPDATE run_agent_flow SET forked_from_run_id=?, forked_from_task=? WHERE run_id=?`,
		sampleGraphParentID, "report", sampleGraphRunID)
	require.NoError(t, err)
	samples.record(contractSampleRequest{
		method: http.MethodGet, route: "/v1/sessions/{sessionID}/graph-runs", auth: true,
		values: map[string]string{"sessionID": graphSession.ID}, status: http.StatusOK,
	})
	samples.record(contractSampleRequest{
		method: http.MethodGet, route: "/v1/sessions/{sessionID}/graph-runs/{runID}", auth: true,
		values: map[string]string{"sessionID": graphSession.ID, "runID": sampleGraphRunID},
		status: http.StatusOK,
	})
	// The fork answer is a new RunAgentFlow carrying lineage back to the source
	// run. The seam is stubbed rather than driven through graphrun.Service.Fork:
	// the sample pins the response shape (the three lineage fields and a fresh
	// pending run), and a real fork needs a frozen revision plus a free Session
	// that have nothing to do with the shape. The source row seeded above is what
	// loadSessionGraphRun reads before the seam is reached.
	forkTime := time.Date(2026, 11, 15, 0, 0, 0, 0, time.UTC)
	server.GraphRunFork = func(_ context.Context, projectID, sessionID, runID, fromTask, toRevision, _ string) (*domain.RunAgentFlow, error) {
		return &domain.RunAgentFlow{
			RunID: "9a4f2c1e-6b8d-4e3a-b1c7-2d5f0a9e8b34", SessionID: sessionID, ProjectID: projectID,
			FlowVersionID: "qc-sample@v000001", ManifestDigest: "4b1d0a7c9e2f3568",
			State: domain.FlowStatePending, InputsJSON: json.RawMessage(`{"inputs":{},"vars":{}}`),
			ForkedFromRunID: runID, ForkedFromTask: fromTask, ForkReplayed: true,
			CreatedAt: forkTime, UpdatedAt: forkTime,
		}, nil
	}
	samples.record(contractSampleRequest{
		method: http.MethodPost, route: "/v1/sessions/{sessionID}/graph-runs/{runID}/fork", auth: true,
		values: map[string]string{"sessionID": graphSession.ID, "runID": sampleGraphRunID},
		body:   map[string]any{"fromTask": "report"}, status: http.StatusCreated,
	})
	// The fork preview writes nothing, so its seam is stubbed the same way: the
	// sample pins the report shape (carried handles plus a reason per re-run task),
	// which is what the reader decides on before agreeing to spend.
	server.GraphRunForkPreview = func(_ context.Context, _, _, _, fromTask, toRevision string) (*domain.ForkPreview, error) {
		return &domain.ForkPreview{
			FromTask: fromTask, ToRevision: toRevision,
			Carried: []string{"inspect"},
			Rerun: []domain.ForkRerun{
				{Task: "report", Reason: "replayed from fromTask"},
				{Task: "stats", Reason: "execution identity changed in the target revision"},
			},
		}, nil
	}
	samples.record(contractSampleRequest{
		method: http.MethodGet, route: "/v1/sessions/{sessionID}/graph-runs/{runID}/fork-preview", auth: true,
		values: map[string]string{"sessionID": graphSession.ID, "runID": sampleGraphRunID},
		query:  map[string]string{"fromTask": "report", "toRevision": "v000002"}, status: http.StatusOK,
	})
	// Which Projects would run this Graph. The bindings are written straight to the
	// store: a sampled PUT would collide with the createProject sample above
	// (one sample per operation and status), and only the read shape matters here.
	// The second Project carries a disabled, revision-less binding — "bound but off"
	// is a different answer for the reader, and an empty revision is legal, so the
	// sample has to prove it serializes.
	secondProject, _, err := server.Projects.Files.CreateWithWorkspace(context.Background(),
		domain.CreateProjectInput{Name: "contract-2", HostPath: hostPath})
	require.NoError(t, err)
	_, err = server.Projects.Files.UpdateGraphBindings(context.Background(), project.Project.ID,
		func(list *[]projectstore.GraphBinding) error {
			*list = append(*list, projectstore.GraphBinding{
				SourceKind: projectstore.SourceKindGraph, GraphID: "qc", Revision: "v000001", Enabled: true,
			})
			return nil
		})
	require.NoError(t, err)
	_, err = server.Projects.Files.UpdateGraphBindings(context.Background(), secondProject.ID,
		func(list *[]projectstore.GraphBinding) error {
			*list = append(*list, projectstore.GraphBinding{
				SourceKind: projectstore.SourceKindGraph, GraphID: "qc", Enabled: false,
			})
			return nil
		})
	require.NoError(t, err)
	samples.record(contractSampleRequest{
		method: http.MethodGet, route: "/v1/graphs/{graphID}/bindings", auth: true,
		values: map[string]string{"graphID": "qc"}, status: http.StatusOK,
	})
	// The Graph-private Hero draft behind a local/<id> reference. Recorded last:
	// the sample normaliser numbers stand-ins in encounter order, and inserting
	// these earlier would renumber every sample recorded after them.
	localHeroSample := samples.record(contractSampleRequest{
		method: http.MethodGet, route: "/v1/graphs/{graphID}/heroes/{heroID}", auth: true,
		values: map[string]string{"graphID": "qc", "heroID": "qc-check"}, status: http.StatusOK,
	})
	var localHeroDetail struct {
		Digest   string         `json:"digest"`
		Document map[string]any `json:"document"`
	}
	decodeData(t, localHeroSample, &localHeroDetail)
	require.NotEmpty(t, localHeroDetail.Digest)
	editedLocalHero := map[string]any{}
	for key, value := range localHeroDetail.Document {
		editedLocalHero[key] = value
	}
	editedLocalHero["prompt"] = "Check the QC report, then submit a verdict with the failing checks."
	samples.record(contractSampleRequest{
		method: http.MethodPatch, route: "/v1/graphs/{graphID}/heroes/{heroID}", auth: true,
		values: map[string]string{"graphID": "qc", "heroID": "qc-check"},
		body:   map[string]any{"expectedDigest": localHeroDetail.Digest, "document": editedLocalHero},
		status: http.StatusOK,
	})

	// setupServer leaves StandingApprovals and Attention nil (their routes answer
	// 503/500 without them); the scope middleware binds each repo's DB per request.
	server.StandingApprovals = &store.StandingApprovalRepo{}
	server.Attention = &store.AttentionRepo{}

	// Review R1 batch 1: the Run/approval read paths a client polls while a turn
	// is in flight, plus the authoring reads behind them. Recorded after every
	// existing sample so the normaliser's encounter-order stand-ins do not
	// renumber anything already captured. Empty-list samples pin the envelope;
	// their element shapes need an executing-Run fixture (a later batch).
	samples.record(contractSampleRequest{
		method: http.MethodGet, route: "/v1/sessions/{sessionID}", auth: true,
		values: sessionRoute, status: http.StatusOK,
	})
	samples.record(contractSampleRequest{
		method: http.MethodGet, route: "/v1/sessions/{sessionID}/stats", auth: true,
		values: sessionRoute, status: http.StatusOK,
	})
	samples.record(contractSampleRequest{
		method: http.MethodGet, route: "/v1/sessions/{sessionID}/branches", auth: true,
		values: sessionRoute, status: http.StatusOK,
	})
	// The transcript read needs a committed Run: the fixture's own Run stays
	// queued so `cancelRun` below still answers 200, and a queued Run has no
	// transcript (500). A fresh Session gets its own turn, claimed and finalized
	// through the same scoped repos the middleware builds.
	transcriptSession := request(t, handler, http.MethodPost,
		"/v1/projects/"+project.Project.ID+"/sessions",
		map[string]any{"title": "contract transcript"}, true)
	require.Equal(t, http.StatusCreated, transcriptSession.Code, transcriptSession.Body.String())
	var transcriptSessionBody domain.Session
	decodeData(t, transcriptSession, &transcriptSessionBody)
	transcriptTurn := request(t, handler, http.MethodPost,
		"/v1/sessions/"+transcriptSessionBody.ID+"/turns",
		map[string]any{"text": "transcript"}, true)
	require.Equal(t, http.StatusAccepted, transcriptTurn.Code, transcriptTurn.Body.String())
	var transcriptSubmission domain.TurnSubmission
	decodeData(t, transcriptTurn, &transcriptSubmission)
	transcriptDB, err := server.SessionStores.OpenSession(context.Background(), transcriptSessionBody.ID)
	require.NoError(t, err)
	transcriptRuns := server.withSessionDB(transcriptDB, transcriptSessionBody.ID).Runs
	_, err = transcriptRuns.Claim(context.Background(), transcriptSubmission.Run.ID)
	require.NoError(t, err)
	require.NoError(t, transcriptRuns.FinalizeSuccess(context.Background(), transcriptSubmission.Run.ID, domain.RunOutput{
		Messages: []domain.ChatMessage{{Role: domain.RoleAssistant, Content: []domain.ContentBlock{
			{Kind: domain.ContentText, Text: "contract answer"},
		}}},
	}))
	samples.record(contractSampleRequest{
		method: http.MethodGet, route: "/v1/runs/{runID}/messages", auth: true,
		values: map[string]string{"runID": transcriptSubmission.Run.ID}, status: http.StatusOK,
	})
	samples.record(contractSampleRequest{
		method: http.MethodGet, route: "/v1/graphs/{graphID}", auth: true,
		values: map[string]string{"graphID": "qc"}, status: http.StatusOK,
	})
	samples.record(contractSampleRequest{
		method: http.MethodGet, route: "/v1/global-heroes/{heroID}/versions", auth: true,
		values: map[string]string{"heroID": "reviewer"}, status: http.StatusOK,
	})
	samples.record(contractSampleRequest{
		method: http.MethodGet, route: "/v1/global-heroes/{heroID}/resolved", auth: true,
		values: map[string]string{"heroID": "reviewer"}, status: http.StatusOK,
	})
	samples.record(contractSampleRequest{
		method: http.MethodGet, route: "/v1/sessions/{sessionID}/standing-approvals", auth: true,
		values: sessionRoute, status: http.StatusOK,
	})
	samples.record(contractSampleRequest{
		method: http.MethodGet, route: "/v1/attention", auth: true, status: http.StatusOK,
	})
	samples.record(contractSampleRequest{
		method: http.MethodGet, route: "/v1/sessions/{sessionID}/attention", auth: true,
		values: sessionRoute, status: http.StatusOK,
	})
	// The decision path's rejection envelope: a client that mis-parses this
	// cannot tell "approval gone" from "decision failed".
	samples.record(contractSampleRequest{
		method: http.MethodPost, route: "/v1/approval-requests/{approvalID}/decision", auth: true,
		values: map[string]string{"approvalID": "00000000-0000-0000-0000-000000000000"},
		body:   map[string]any{"decision": "approved"},
		status: http.StatusNotFound,
	})
	// Last: cancelling mutates the Run every earlier sample read.
	samples.record(contractSampleRequest{
		method: http.MethodPost, route: "/v1/runs/{runID}/cancel", auth: true,
		values: runRoute, status: http.StatusOK,
	})

	// Review R1 batch 2: the approval/freeze-policy decisions, the Run/AgentFlow
	// lifecycle verbs, the attention dismiss and the Project binding writes.
	// Recorded after every earlier sample for the same encounter-order reason as
	// batch 1; the normaliser's stand-in maps are shared, so ids and timestamps
	// seeded above keep their numbers.

	// Check approvals need the runner template; setupServer leaves CheckRunner nil
	// (the routes answer 503). The request-scoped DB is bound per request. The run
	// is a third row in the graph Session: the two seeded above are terminal, and
	// a decision on a terminal run answers 409.
	server.CheckRunner = &store.CheckTaskRunner{}
	const sampleCheckRunID = "7d3b9e2a-4c1f-4e8b-a2d6-8f0c3b5e7a12"
	_, err = graphSessionDB.Exec(`INSERT INTO run_agent_flow
		(run_id,session_id,project_id,flow_version_id,manifest_digest,inputs_json,state,
		 total_tokens_used,created_at,updated_at,definition_json,config_digest)
		VALUES (?,?,?,?,?,?,?,?,?,?,?,?)`,
		sampleCheckRunID, graphSession.ID, project.Project.ID, "qc-sample@v000001",
		"4b1d0a7c9e2f3568", `{"inputs":{},"vars":{}}`, "running", 0,
		sampleGraphTime, sampleGraphTime, "{}", "sha256:"+strings.Repeat("0", 64))
	require.NoError(t, err)
	_, err = graphSessionDB.Exec(`INSERT INTO run_agent_flow_nodes (run_id,task_index,handle,terminal_state,created_at)
		VALUES (?,0,'gate','running',?)`, sampleCheckRunID, sampleGraphTime)
	require.NoError(t, err)
	require.NoError(t, (&store.CheckTaskRunner{DB: graphSessionDB}).CreateCheckApproval(
		context.Background(), sampleCheckRunID, 0, "go test ./..."))
	checkRunRoute := map[string]string{"sessionID": graphSession.ID, "runID": sampleCheckRunID}
	samples.record(contractSampleRequest{
		method: http.MethodGet, route: "/v1/sessions/{sessionID}/graph-runs/{runID}/check-approvals", auth: true,
		values: checkRunRoute, status: http.StatusOK,
	})
	samples.record(contractSampleRequest{
		method: http.MethodPost, route: "/v1/sessions/{sessionID}/graph-runs/{runID}/check-approvals/{taskIndex}/decision", auth: true,
		values: map[string]string{"sessionID": graphSession.ID, "runID": sampleCheckRunID, "taskIndex": "0"},
		body:   map[string]any{"decision": "approved", "clientRequestId": "contract-sample-check"},
		status: http.StatusOK,
	})

	// The freeze-policy surface: a tool policy version and the list that shows it.
	// The Policies file store is already wired by setupServer.
	samples.record(contractSampleRequest{
		method: http.MethodPost, route: "/v1/policy-profiles", auth: true,
		body:   map[string]any{"name": "contract tool policy", "kind": "tool", "config": map[string]any{"mode": "ask"}},
		status: http.StatusCreated,
	})
	samples.record(contractSampleRequest{
		method: http.MethodGet, route: "/v1/policy-profiles", auth: true, status: http.StatusOK,
	})

	// retryRun only accepts a failed/interrupted agent Run whose turn is still the
	// Session leaf and whose output was never projected: the fixture's own Runs are
	// cancelled (cancelRun above) or succeeded with messages. A fresh Session gets
	// its turn claimed and failed through the same scoped repos the middleware
	// builds, leaving the leaf on the user message with nothing projected.
	retrySession := request(t, handler, http.MethodPost,
		"/v1/projects/"+project.Project.ID+"/sessions",
		map[string]any{"title": "contract retry"}, true)
	require.Equal(t, http.StatusCreated, retrySession.Code, retrySession.Body.String())
	var retrySessionBody domain.Session
	decodeData(t, retrySession, &retrySessionBody)
	retryTurn := request(t, handler, http.MethodPost,
		"/v1/sessions/"+retrySessionBody.ID+"/turns",
		map[string]any{"text": "retry me"}, true)
	require.Equal(t, http.StatusAccepted, retryTurn.Code, retryTurn.Body.String())
	var retrySubmission domain.TurnSubmission
	decodeData(t, retryTurn, &retrySubmission)
	retryDB, err := server.SessionStores.OpenSession(context.Background(), retrySessionBody.ID)
	require.NoError(t, err)
	retryRuns := server.withSessionDB(retryDB, retrySessionBody.ID).Runs
	_, err = retryRuns.Claim(context.Background(), retrySubmission.Run.ID)
	require.NoError(t, err)
	require.NoError(t, retryRuns.Fail(context.Background(), retrySubmission.Run.ID, "provider_error", "contract failure"))
	retryResponse := samples.record(contractSampleRequest{
		method: http.MethodPost, route: "/v1/runs/{runID}/retry", auth: true,
		values: map[string]string{"runID": retrySubmission.Run.ID},
		body:   map[string]any{"clientRequestId": "contract-sample-retry"},
		status: http.StatusAccepted,
	})
	var retried domain.RunRetrySubmission
	decodeData(t, retryResponse, &retried)

	// The Graph Run lifecycle verbs on the check run: cancel requests the flag,
	// resume reopens a terminal run. The cancel answer is the run as loaded before
	// the flag was written — the sample pins what the handler actually answers.
	samples.record(contractSampleRequest{
		method: http.MethodPost, route: "/v1/sessions/{sessionID}/graph-runs/{runID}/cancel", auth: true,
		values: checkRunRoute, status: http.StatusOK,
	})
	// The orchestrator's poll is what settles a cancel-requested run as cancelled;
	// the fixture plays that part so resume has a terminal run to reopen.
	_, err = graphSessionDB.Exec(`UPDATE run_agent_flow SET state='cancelled',
		terminal_reason='cancelled', finished_at=? WHERE run_id=?`, sampleGraphTime, sampleCheckRunID)
	require.NoError(t, err)
	_, err = graphSessionDB.Exec(`UPDATE run_agent_flow_nodes SET terminal_state='cancelled', finished_at=?
		WHERE run_id=? AND task_index=0`, sampleGraphTime, sampleCheckRunID)
	require.NoError(t, err)
	samples.record(contractSampleRequest{
		method: http.MethodPost, route: "/v1/sessions/{sessionID}/graph-runs/{runID}/resume", auth: true,
		values: checkRunRoute, status: http.StatusOK,
	})

	// A notification-only attention item: approval/needs_input items are not
	// dismissible. Seeded after the empty attention lists above so their samples
	// are unchanged; the dismiss route resolves the owning Session by resource id.
	// The DB is re-opened: the 503 sample closed the manager's handles, so the
	// sessionDB captured for the artifact samples is no longer usable.
	attentionDB, err := server.SessionStores.OpenSession(context.Background(), session.ID)
	require.NoError(t, err)
	require.NoError(t, (&store.AttentionRepo{DB: attentionDB}).ProjectAttention(context.Background(),
		project.Project.ID, session.ID, domain.AttentionSourceDelegationCompletion, "contract-delegation", 1,
		domain.AttentionDelegationCompleted, false, map[string]any{"title": "contract delegation completed"}, nil))
	var attentionID string
	require.NoError(t, attentionDB.QueryRow(`SELECT id FROM attention_items WHERE source_id='contract-delegation'`).Scan(&attentionID))
	samples.record(contractSampleRequest{
		method: http.MethodPost, route: "/v1/attention/{attentionID}/dismiss", auth: true,
		values: map[string]string{"attentionID": attentionID},
		body:   map[string]any{"clientRequestId": "contract-sample-dismiss"},
		status: http.StatusOK,
	})

	// The Project-side binding writes: enabling without a revision pins the latest
	// published revision (v000001 from the publish sample above), and the read
	// answers the pinned element rather than an empty array. The graph-scoped
	// bindings sample was recorded before this write, so it is unchanged.
	samples.record(contractSampleRequest{
		method: http.MethodPut, route: "/v1/projects/{projectID}/graph-bindings/{graphID}", auth: true,
		values: map[string]string{"projectID": project.Project.ID, "graphID": "qc"},
		body:   map[string]any{"enabled": true},
		status: http.StatusOK,
	})
	samples.record(contractSampleRequest{
		method: http.MethodGet, route: "/v1/projects/{projectID}/graph-bindings", auth: true,
		values: projectRoute, status: http.StatusOK,
	})

	// Review R1 batch 3: the structured-question answer, queued steering inputs,
	// and the delegation cluster (inspect/handles/retry/authorize/cancel).
	// Recorded after every earlier sample for the same encounter-order reason.

	// A pending question approval: the Run suspends on a structured question and
	// the answer stores the selection and requeues the Run. question_api_test.go
	// pins the behaviour; this sample pins the response shape.
	questionSession := request(t, handler, http.MethodPost,
		"/v1/projects/"+project.Project.ID+"/sessions",
		map[string]any{"title": "contract question"}, true)
	require.Equal(t, http.StatusCreated, questionSession.Code, questionSession.Body.String())
	var questionSessionBody domain.Session
	decodeData(t, questionSession, &questionSessionBody)
	questionDB, err := server.SessionStores.OpenSession(context.Background(), questionSessionBody.ID)
	require.NoError(t, err)
	questionScope := server.withSessionDB(questionDB, questionSessionBody.ID)
	questionTurn, err := questionScope.Runs.SubmitTurn(context.Background(), domain.SubmitTurnInput{
		SessionID: questionSessionBody.ID, ClientRequestID: "contract-question-turn", Text: "ask",
	})
	require.NoError(t, err)
	_, err = questionScope.Runs.Claim(context.Background(), questionTurn.Run.ID)
	require.NoError(t, err)
	questions, err := domain.NormalizeQuestions([]domain.QuestionSpec{{
		ID: "scope", Prompt: "Which samples?", AllowOther: true,
		Options: []domain.QuestionOption{{Label: "All"}, {Label: "Tumor only"}},
	}})
	require.NoError(t, err)
	questionDigest, err := domain.QuestionDigest(questionTurn.Run.ID, "question-call", questions)
	require.NoError(t, err)
	questionApproval, err := questionScope.Approvals.SuspendQuestion(context.Background(), questionTurn.Run.ID, 1, 1,
		questionDigest, json.RawMessage(`{"version":5}`), questions)
	require.NoError(t, err)
	samples.record(contractSampleRequest{
		method: http.MethodPost, route: "/v1/approval-requests/{approvalID}/answer", auth: true,
		values: map[string]string{"approvalID": questionApproval.ID},
		body: map[string]any{
			"clientRequestId": "contract-sample-answer",
			"answers":         []map[string]any{{"questionId": "scope", "values": []string{"Tumor only"}}},
		},
		status: http.StatusOK,
	})

	// Queued steering inputs against the retry batch's queued Run: enqueue pins
	// the pending element, cancel pins the cancelled one. Only the input is
	// cancelled; the Run stays queued.
	queuedInput := samples.record(contractSampleRequest{
		method: http.MethodPost, route: "/v1/runs/{runID}/inputs", auth: true,
		values: map[string]string{"runID": retried.Run.ID},
		body:   map[string]any{"kind": "steer", "text": "narrow the scope", "clientRequestId": "contract-sample-input"},
		status: http.StatusAccepted,
	})
	var inputItem domain.QueuedInput
	decodeData(t, queuedInput, &inputItem)
	samples.record(contractSampleRequest{
		method: http.MethodDelete, route: "/v1/runs/{runID}/inputs/{inputID}", auth: true,
		values: map[string]string{"runID": retried.Run.ID, "inputID": inputItem.ID},
		status: http.StatusOK,
	})

	// The delegation cluster on one settled mixed group (one success, one
	// failure) — the fixture delegations_inspect_test.go pins behaviour for.
	// The parent Run stays running; the generation settles when both children
	// finalize, which is also what writes the completion the handle read returns.
	delegationSession := request(t, handler, http.MethodPost,
		"/v1/projects/"+project.Project.ID+"/sessions",
		map[string]any{"title": "contract delegation group"}, true)
	require.Equal(t, http.StatusCreated, delegationSession.Code, delegationSession.Body.String())
	var delegationSessionBody domain.Session
	decodeData(t, delegationSession, &delegationSessionBody)
	delegationDB, err := server.SessionStores.OpenSession(context.Background(), delegationSessionBody.ID)
	require.NoError(t, err)
	delegationScope := server.withSessionDB(delegationDB, delegationSessionBody.ID)
	delegationTurn, err := delegationScope.Runs.SubmitTurn(context.Background(), domain.SubmitTurnInput{
		SessionID: delegationSessionBody.ID, ClientRequestID: "contract-delegation-parent", Text: "run",
	})
	require.NoError(t, err)
	_, err = delegationScope.Runs.Claim(context.Background(), delegationTurn.Run.ID)
	require.NoError(t, err)
	delegations := &store.DelegationRepo{DB: delegationDB, Policies: server.Delegations.Policies}
	failItem := apiExplorerItem(t, delegationDB)
	failItem.Name = "fail"
	group, items, children, err := delegations.CreateGroupWithChildren(context.Background(), store.CreateDelegationGroupInput{
		ParentRunID: delegationTurn.Run.ID, ParentToolCallID: "call-1", Strategy: domain.DelegationStrategyParallel,
		Items: []store.CreateDelegationItemInput{apiExplorerItem(t, delegationDB), failItem},
	}, delegationSessionBody.ID)
	require.NoError(t, err)
	require.Len(t, children, 2)
	_, err = delegationDB.Exec(`INSERT INTO tool_calls
		(id,run_id,seq,tool_call_id,tool_name,arguments_json,status,started_at)
		VALUES('tc-contract-delegation',?,1,'call-1','delegate_tasks','{}','completed',CURRENT_TIMESTAMP)`,
		delegationTurn.Run.ID)
	require.NoError(t, err)
	for index, child := range children {
		_, err = delegationScope.Runs.Claim(context.Background(), child.ID)
		require.NoError(t, err)
		if index == 0 {
			require.NoError(t, delegationScope.Runs.FinalizeChildSuccess(context.Background(), child.ID, domain.RunOutput{
				Messages: []domain.ChatMessage{{Role: domain.RoleAssistant,
					Content: []domain.ContentBlock{{Kind: domain.ContentText, Text: "ok"}}}},
				Terminal: &domain.SubmitResult{Status: domain.SubmitCompleted, Summary: "found README"},
			}))
		} else {
			_, _, failErr := delegationScope.Runs.FinalizeChildFailure(context.Background(), child.ID, "provider_unavailable", "boom")
			require.NoError(t, failErr)
		}
	}
	samples.record(contractSampleRequest{
		method: http.MethodGet, route: "/v1/delegations/{groupID}", auth: true,
		values: map[string]string{"groupID": group.ID}, status: http.StatusOK,
	})
	samples.record(contractSampleRequest{
		method: http.MethodGet, route: "/v1/sessions/{sessionID}/delegation-handles", auth: true,
		values: map[string]string{"sessionID": delegationSessionBody.ID}, status: http.StatusOK,
	})
	var handleID string
	require.NoError(t, delegationDB.QueryRow(`SELECT id FROM delegation_handles WHERE group_id=?`, group.ID).Scan(&handleID))
	samples.record(contractSampleRequest{
		method: http.MethodGet, route: "/v1/delegation-handles/{handleID}", auth: true,
		values: map[string]string{"handleID": handleID}, status: http.StatusOK,
	})
	// A budget increase returns a pending authorization instead of child Runs;
	// the approved decision materializes them, and cancel settles the generation.
	delegationRetry := samples.record(contractSampleRequest{
		method: http.MethodPost, route: "/v1/delegations/{groupID}/retry", auth: true,
		values: map[string]string{"groupID": group.ID},
		body: map[string]any{
			"expectedGeneration": 0, "itemIds": []string{items[1].ID},
			"clientRequestId": "contract-sample-delegation-retry",
			"budgetOverrides": map[string]any{items[1].ID: map[string]any{
				"maxModelCalls": 4, "maxToolCalls": 8, "maxTotalTokens": 20000,
				"maxOutputTokens": 4000, "maxCostUsdMicros": 100000, "maxWallTimeMs": 120000,
			}},
		},
		status: http.StatusOK,
	})
	var retryPayload struct {
		Approval *domain.DelegationApprovalRequest `json:"approval"`
	}
	decodeData(t, delegationRetry, &retryPayload)
	require.NotNil(t, retryPayload.Approval)
	samples.record(contractSampleRequest{
		method: http.MethodPost, route: "/v1/delegation-approvals/{approvalID}/decision", auth: true,
		values: map[string]string{"approvalID": retryPayload.Approval.ID},
		body:   map[string]any{"decision": "approved", "clientRequestId": "contract-sample-delegation-decision"},
		status: http.StatusOK,
	})
	samples.record(contractSampleRequest{
		method: http.MethodPost, route: "/v1/delegations/{groupID}/cancel", auth: true,
		values: map[string]string{"groupID": group.ID}, status: http.StatusOK,
	})

	// Parent-visible activity and a follow-up continuation. The cancelled retry
	// generation leaves the succeeded item's generation-0 attempt selected,
	// which is the source a follow-up builds on.
	samples.record(contractSampleRequest{
		method: http.MethodGet, route: "/v1/runs/{runID}/children", auth: true,
		values: map[string]string{"runID": delegationTurn.Run.ID}, status: http.StatusOK,
	})
	var succeededAttemptID string
	require.NoError(t, delegationDB.QueryRow(`SELECT id FROM delegation_item_attempts
		WHERE item_id=? AND generation=0`, items[0].ID).Scan(&succeededAttemptID))
	samples.record(contractSampleRequest{
		method: http.MethodPost, route: "/v1/delegation-items/{itemID}/{command}", auth: true,
		values: map[string]string{"itemID": items[0].ID, "command": "follow-up"},
		body: map[string]any{
			"sourceAttemptId": succeededAttemptID, "expectedGeneration": 1,
			"text": "expand the findings", "clientRequestId": "contract-sample-follow-up",
		},
		status: http.StatusOK,
	})

	// Run inspection surfaces on one completed Run. Wall times are pinned:
	// the normalizer leaves numbers alone, so a measured duration would diff
	// on every run.
	inspectionSession := request(t, handler, http.MethodPost,
		"/v1/projects/"+project.Project.ID+"/sessions",
		map[string]any{"title": "contract run inspection"}, true)
	require.Equal(t, http.StatusCreated, inspectionSession.Code, inspectionSession.Body.String())
	var inspectionSessionBody domain.Session
	decodeData(t, inspectionSession, &inspectionSessionBody)
	inspectionDB, err := server.SessionStores.OpenSession(context.Background(), inspectionSessionBody.ID)
	require.NoError(t, err)
	inspectionScope := server.withSessionDB(inspectionDB, inspectionSessionBody.ID)
	inspectionTurn, err := inspectionScope.Runs.SubmitTurn(context.Background(), domain.SubmitTurnInput{
		SessionID: inspectionSessionBody.ID, ClientRequestID: "contract-inspection-turn", Text: "inspect",
	})
	require.NoError(t, err)
	_, err = inspectionScope.Runs.Claim(context.Background(), inspectionTurn.Run.ID)
	require.NoError(t, err)
	require.NoError(t, inspectionScope.Runs.FinalizeSuccess(context.Background(), inspectionTurn.Run.ID, domain.RunOutput{
		Messages: []domain.ChatMessage{{Role: domain.RoleAssistant, Content: []domain.ContentBlock{
			{Kind: domain.ContentText, Text: "inspection answer"},
		}}},
	}))
	inspectionBase := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	_, err = inspectionDB.Exec(`UPDATE agent_runs SET created_at=?, finished_at=? WHERE id=?`,
		inspectionBase.Format(time.RFC3339Nano), inspectionBase.Add(4*time.Second).Format(time.RFC3339Nano),
		inspectionTurn.Run.ID)
	require.NoError(t, err)

	// The frozen prompt composition the executor records before the first
	// Provider request, seeded as the same rows FreezeSystemPromptComposition
	// writes: a snapshot on the Run and the composed text in prompt_blobs.
	promptText := "contract frozen system prompt"
	composedDigest := systemprompt.TextDigest(promptText)
	sections := []domain.PromptSection{{
		ID: "base", Kind: domain.PromptSectionBase, Source: "platform:base@1",
		Bytes: len(promptText), Digest: composedDigest,
	}}
	sectionsDigest, err := systemprompt.SectionsDigest(sections)
	require.NoError(t, err)
	snapshotJSON, err := json.Marshal(domain.SystemPromptSnapshot{
		Version: 1, AgentProfileID: "default", AgentPrompt: promptText, PlatformVersion: "contract",
		Digest: composedDigest, Sections: sections, SectionsDigest: sectionsDigest,
		ComposedDigest: composedDigest, SkillCatalogState: domain.SkillCatalogDisabled,
	})
	require.NoError(t, err)
	_, err = inspectionDB.Exec(`INSERT INTO prompt_blobs (digest, bytes, text, created_at) VALUES (?,?,?,?)`,
		composedDigest, len(promptText), promptText, inspectionBase.Format(time.RFC3339Nano))
	require.NoError(t, err)
	_, err = inspectionDB.Exec(`UPDATE agent_runs SET system_prompt_snapshot_json=? WHERE id=?`,
		string(snapshotJSON), inspectionTurn.Run.ID)
	require.NoError(t, err)
	samples.record(contractSampleRequest{
		method: http.MethodGet, route: "/v1/runs/{runID}/prompt", auth: true,
		values: map[string]string{"runID": inspectionTurn.Run.ID}, status: http.StatusOK,
	})

	mcpRuns := &store.MCPRunRepo{DB: inspectionDB}
	_, err = mcpRuns.FreezeServerWithTools(context.Background(), store.RunMCPServerSnapshot{
		RunID: inspectionTurn.Run.ID, BindingID: "binding-contract", BindingRevision: 1,
		ProfileVersionID: "mcp-profile-v1", ConfigDigest: "sha256:contract-config",
		NegotiatedProtocol: "2025-06-18", ServerIdentityDigest: "sha256:contract-identity",
		CatalogDigest: "sha256:contract-catalog", Required: true,
		Instructions: "answer with citations", InstructionsDigest: "sha256:contract-instructions",
	}, []store.RunMCPToolSnapshot{{
		RemoteName: "search", ExposedName: "contract_search", Description: "Search the workspace",
		InputSchema: json.RawMessage(`{"type":"object"}`), SchemaDigest: "sha256:contract-tool",
		RiskClass: domain.RiskReadOnly, ExecutionClass: domain.ExecutionReadOnly, SourceKind: "managed",
	}})
	require.NoError(t, err)
	samples.record(contractSampleRequest{
		method: http.MethodGet, route: "/v1/runs/{runID}/mcp", auth: true,
		values: map[string]string{"runID": inspectionTurn.Run.ID}, status: http.StatusOK,
	})

	inspectionCalls := &store.CallRepo{DB: inspectionDB}
	require.NoError(t, inspectionCalls.ModelStarted(context.Background(), domain.ModelCallStart{
		ID: "mc-contract-inspection", RunID: inspectionTurn.Run.ID, Iteration: 1, Attempt: 1,
		RequestGeneration: 1, Purpose: domain.ModelCallAgentTurn,
	}))
	require.NoError(t, inspectionCalls.ModelCompleted(context.Background(), domain.ModelCallFinish{
		ID: "mc-contract-inspection", RunID: inspectionTurn.Run.ID, Iteration: 1, Attempt: 1,
		RequestGeneration: 1, Purpose: domain.ModelCallAgentTurn, StopReason: domain.StopReasonStop,
		Usage: domain.Usage{OutputTokens: 100}, FirstTokenAt: inspectionBase.Add(time.Second),
	}))
	_, err = inspectionDB.Exec(`UPDATE model_calls SET started_at=?, finished_at=? WHERE id=?`,
		inspectionBase.Format(time.RFC3339Nano), inspectionBase.Add(3*time.Second).Format(time.RFC3339Nano),
		"mc-contract-inspection")
	require.NoError(t, err)
	samples.record(contractSampleRequest{
		method: http.MethodGet, route: "/v1/sessions/{sessionID}/turn-metrics", auth: true,
		values: map[string]string{"sessionID": inspectionSessionBody.ID}, status: http.StatusOK,
	})

	usagePayload, err := json.Marshal(domain.SessionContextUsage{
		ContextWindow: 200000, ProjectedTokens: 12000, SystemTokens: 3000, ToolsTokens: 2000, MessageTokens: 7000,
		Categories: []domain.ContextCategory{
			{Key: "system", Tokens: 3000}, {Key: "tools", Tokens: 2000}, {Key: "messages", Tokens: 7000},
		},
		CategoriesVersion: 1,
	})
	require.NoError(t, err)
	_, err = (&store.EventRepo{DB: inspectionDB}).Append(context.Background(), inspectionTurn.Run.ID,
		domain.PendingEvent{EventType: "context_usage", Payload: usagePayload})
	require.NoError(t, err)
	samples.record(contractSampleRequest{
		method: http.MethodGet, route: "/v1/sessions/{sessionID}/context-usage", auth: true,
		values: map[string]string{"sessionID": inspectionSessionBody.ID}, status: http.StatusOK,
	})

	// Recovery reads the active lineage's failed Run; archive/restore then move
	// the same Session through its lifecycle without touching canonical history.
	recoverySession := request(t, handler, http.MethodPost,
		"/v1/projects/"+project.Project.ID+"/sessions",
		map[string]any{"title": "contract recovery"}, true)
	require.Equal(t, http.StatusCreated, recoverySession.Code, recoverySession.Body.String())
	var recoverySessionBody domain.Session
	decodeData(t, recoverySession, &recoverySessionBody)
	recoveryDB, err := server.SessionStores.OpenSession(context.Background(), recoverySessionBody.ID)
	require.NoError(t, err)
	recoveryScope := server.withSessionDB(recoveryDB, recoverySessionBody.ID)
	recoveryTurn, err := recoveryScope.Runs.SubmitTurn(context.Background(), domain.SubmitTurnInput{
		SessionID: recoverySessionBody.ID, ClientRequestID: "contract-recovery-turn", Text: "recover",
	})
	require.NoError(t, err)
	_, err = recoveryScope.Runs.Claim(context.Background(), recoveryTurn.Run.ID)
	require.NoError(t, err)
	require.NoError(t, recoveryScope.Runs.Fail(context.Background(), recoveryTurn.Run.ID,
		"provider_error", "contract failure"))
	samples.record(contractSampleRequest{
		method: http.MethodGet, route: "/v1/sessions/{sessionID}/recovery", auth: true,
		values: map[string]string{"sessionID": recoverySessionBody.ID}, status: http.StatusOK,
	})
	samples.record(contractSampleRequest{
		method: http.MethodPost, route: "/v1/sessions/{sessionID}/archive", auth: true,
		values: map[string]string{"sessionID": recoverySessionBody.ID}, status: http.StatusOK,
	})
	samples.record(contractSampleRequest{
		method: http.MethodPost, route: "/v1/sessions/{sessionID}/restore", auth: true,
		values: map[string]string{"sessionID": recoverySessionBody.ID}, status: http.StatusOK,
	})

	// Session defaults and lineage navigation. Branch operations come before
	// compaction: a manual compaction queues a Run, and a busy Session refuses
	// branch creation/activation.
	samples.record(contractSampleRequest{
		method: http.MethodPatch, route: "/v1/sessions/{sessionID}", auth: true,
		values: map[string]string{"sessionID": inspectionSessionBody.ID},
		body:   map[string]any{"title": "contract inspection renamed"}, status: http.StatusOK,
	})
	var branchPointID string
	require.NoError(t, transcriptDB.QueryRow(`SELECT id FROM messages
		WHERE session_id=? AND role='user'`, transcriptSessionBody.ID).Scan(&branchPointID))
	branchCreated := samples.record(contractSampleRequest{
		method: http.MethodPost, route: "/v1/sessions/{sessionID}/branches", auth: true,
		values: map[string]string{"sessionID": transcriptSessionBody.ID},
		body:   map[string]any{"fromMessageId": branchPointID, "label": "contract branch"},
		status: http.StatusCreated,
	})
	var branchNavigation domain.BranchNavigation
	decodeData(t, branchCreated, &branchNavigation)
	var mainBranchID string
	for _, branch := range branchNavigation.Branches {
		if !branch.Active {
			mainBranchID = branch.ID
		}
	}
	require.NotEmpty(t, mainBranchID)
	samples.record(contractSampleRequest{
		method: http.MethodPost, route: "/v1/sessions/{sessionID}/branches/{branchID}/activate", auth: true,
		values: map[string]string{"sessionID": transcriptSessionBody.ID, "branchID": mainBranchID},
		status: http.StatusOK,
	})
	var compactionLeafID string
	require.NoError(t, transcriptDB.QueryRow(`SELECT active_leaf_message_id FROM sessions
		WHERE id=?`, transcriptSessionBody.ID).Scan(&compactionLeafID))
	compactionCreated := samples.record(contractSampleRequest{
		method: http.MethodPost, route: "/v1/sessions/{sessionID}/compactions", auth: true,
		values: map[string]string{"sessionID": transcriptSessionBody.ID},
		body: map[string]any{
			"baseMessageId": compactionLeafID, "clientRequestId": "contract-sample-compaction",
			"instructions": "keep the sample ids",
		},
		status: http.StatusAccepted,
	})
	var compactionSubmission domain.CompactionSubmission
	decodeData(t, compactionCreated, &compactionSubmission)
	samples.record(contractSampleRequest{
		method: http.MethodGet, route: "/v1/compactions/{compactionID}", auth: true,
		values: map[string]string{"compactionID": compactionSubmission.CompactionID}, status: http.StatusOK,
	})

	// Provider/Model settings. The fixture key is a dummy: both handlers blank
	// APIKey before answering, so no credential material reaches a sample.
	providerCreated := samples.record(contractSampleRequest{
		method: http.MethodPost, route: "/v1/provider-profiles", auth: true,
		body: map[string]any{
			"name": "Contract Provider", "key": "contract-provider",
			"providerType": "openai-compatible", "baseUrl": "https://contract.example.invalid/v1",
			"apiKey": "contract-dummy-key",
		},
		status: http.StatusCreated,
	})
	var providerProfile domain.ProviderProfile
	decodeData(t, providerCreated, &providerProfile)
	samples.record(contractSampleRequest{
		method: http.MethodGet, route: "/v1/provider-profiles", auth: true, status: http.StatusOK,
	})
	modelCreated := samples.record(contractSampleRequest{
		method: http.MethodPost, route: "/v1/model-profiles", auth: true,
		body: map[string]any{
			"providerId": providerProfile.ID, "modelName": "contract-model", "displayName": "Contract Model",
			"contextWindow": 128000, "maxOutputTokens": 4096,
			"inputCostUsdMicrosPerMillion": 1000000, "outputCostUsdMicrosPerMillion": 2000000,
			"supportsVision": false, "supportsToolUse": true, "supportsThinking": false,
			"thinkingDialect": "none", "supportedThinkingEfforts": []string{}, "isDefault": false,
		},
		status: http.StatusCreated,
	})
	var modelProfile domain.ModelProfile
	decodeData(t, modelCreated, &modelProfile)
	samples.record(contractSampleRequest{
		method: http.MethodGet, route: "/v1/model-profiles", auth: true, status: http.StatusOK,
	})
	samples.record(contractSampleRequest{
		method: http.MethodPut, route: "/v1/model-profiles/{modelID}/default", auth: true,
		values: map[string]string{"modelID": url.PathEscape(modelProfile.ID)}, status: http.StatusOK,
	})

	// Prompt templates. The service reads the same trust store the workspace
	// trust grant above wrote to, so the project catalog resolves without a
	// second grant.
	promptsHome := t.TempDir()
	globalPrompts, err := prompts.OpenGlobalStore(promptsHome)
	require.NoError(t, err)
	t.Cleanup(func() { globalPrompts.Close() })
	builtinPrompts, err := prompts.LoadBuiltins()
	require.NoError(t, err)
	server.Prompts = &prompts.Service{
		HomeDir: promptsHome, Projects: server.Projects, TrustStore: trustStore,
		Builtins: builtinPrompts, GlobalStore: globalPrompts,
	}
	// The create answers 201 with no body, so it is fixture setup, not a sample.
	templateCreated := request(t, handler, http.MethodPost, "/v1/prompt-templates",
		map[string]any{
			"name": "contract-template", "description": "contract sample template",
			"argumentHint": "<text>", "body": "Say $1",
		}, true)
	require.Equal(t, http.StatusCreated, templateCreated.Code, templateCreated.Body.String())
	samples.record(contractSampleRequest{
		method: http.MethodGet, route: "/v1/prompt-templates/{name}", auth: true,
		values: map[string]string{"name": "contract-template"}, status: http.StatusOK,
	})
	samples.record(contractSampleRequest{
		method: http.MethodPut, route: "/v1/prompt-templates/{name}", auth: true,
		values: map[string]string{"name": "contract-template"},
		body: map[string]any{
			"description":  "contract sample template updated",
			"argumentHint": "<text>", "body": "Say $1 again",
		},
		status: http.StatusOK,
	})
	samples.record(contractSampleRequest{
		method: http.MethodGet, route: "/v1/prompt-templates", auth: true, status: http.StatusOK,
	})
	samples.record(contractSampleRequest{
		method: http.MethodGet, route: "/v1/projects/{projectID}/prompt-templates", auth: true,
		values: projectRoute, status: http.StatusOK,
	})
	samples.record(contractSampleRequest{
		method: http.MethodPost, route: "/v1/projects/{projectID}/prompt-templates/expand", auth: true,
		values: projectRoute, body: map[string]any{"invocation": "/contract-template hello"},
		status: http.StatusOK,
	})

	// Skill roots live in the settings file store, and their routes only register
	// when SkillRoots is wired, so the mux is rebuilt after attaching it.
	server.SkillRoots = &store.SkillRootRepo{Settings: &fileconfig.SettingsStore{
		Path: filepath.Join(t.TempDir(), "settings.json"),
	}}
	handler = server.Handler()
	samples.handler = handler
	// A file-backed root id is a digest of its path, which the normalizer does
	// not rewrite; a synthetic constant path keeps the id stable across runs.
	skillRootCreated := samples.record(contractSampleRequest{
		method: http.MethodPost, route: "/v1/skills/roots", auth: true,
		body:   map[string]any{"name": "contract skills", "path": "/contract/skills", "priority": 10},
		status: http.StatusCreated,
	})
	var createdSkillRoot store.SkillRoot
	decodeData(t, skillRootCreated, &createdSkillRoot)
	samples.record(contractSampleRequest{
		method: http.MethodPatch, route: "/v1/skills/roots/{rootID}", auth: true,
		values: map[string]string{"rootID": createdSkillRoot.ID},
		body:   map[string]any{"name": "contract skills renamed", "priority": 20},
		status: http.StatusOK,
	})
	samples.record(contractSampleRequest{
		method: http.MethodGet, route: "/v1/skills/roots", auth: true, status: http.StatusOK,
	})

	// The host picker: the listing lands on HostHome, which already holds the
	// fixture workspace; the create adds one directory under it.
	samples.record(contractSampleRequest{
		method: http.MethodGet, route: "/v1/host/directories", auth: true, status: http.StatusOK,
	})
	samples.record(contractSampleRequest{
		method: http.MethodPost, route: "/v1/host/directories", auth: true,
		body:   map[string]any{"path": server.HostHome, "name": "contract-uploads"},
		status: http.StatusCreated,
	})

	// Setting the global default answers the full profile, not just the flag.
	defaultPolicy, err := server.Policies.CreateVersion(context.Background(), store.CreatePolicyInput{
		Name: "contract default policy", Kind: domain.PolicyKindTool,
		Config: json.RawMessage(`{"mode":"ask"}`),
	})
	require.NoError(t, err)
	samples.record(contractSampleRequest{
		method: http.MethodPut, route: "/v1/policy-profiles/{policyID}/default", auth: true,
		values: map[string]string{"policyID": defaultPolicy.ID}, status: http.StatusOK,
	})

	// Workspace reads: the project's host binding and one directory level. The
	// listing targets a files-only subdirectory: a directory entry's size is
	// filesystem metadata (tmpfs and ext4 disagree), which would diff across
	// machines, while a regular file's size is its content length.
	samples.record(contractSampleRequest{
		method: http.MethodGet, route: "/v1/projects/{projectID}/workspace", auth: true,
		values: projectRoute, status: http.StatusOK,
	})
	listingDir := request(t, handler, http.MethodPost, "/v1/projects/"+project.Project.ID+"/files/create",
		map[string]any{"path": "/workspace/listing", "kind": "directory"}, true)
	require.Equal(t, http.StatusCreated, listingDir.Code, listingDir.Body.String())
	listingFile := request(t, handler, http.MethodPost, "/v1/projects/"+project.Project.ID+"/files/create",
		map[string]any{"path": "/workspace/listing/contract.txt", "kind": "file", "content": "sampled"}, true)
	require.Equal(t, http.StatusCreated, listingFile.Code, listingFile.Body.String())
	samples.record(contractSampleRequest{
		method: http.MethodGet, route: "/v1/projects/{projectID}/files", auth: true,
		values: projectRoute, query: map[string]string{"path": "/workspace/listing"},
		status: http.StatusOK,
	})

	// Provider/Model updates reuse the profiles created above; the provider key
	// stays a dummy and the handler blanks it before answering.
	samples.record(contractSampleRequest{
		method: http.MethodPut, route: "/v1/provider-profiles/{providerID}", auth: true,
		values: map[string]string{"providerID": providerProfile.ID},
		body: map[string]any{
			"name": "Contract Provider Renamed", "baseUrl": "https://contract.example.invalid/v1",
			"apiKey": "contract-dummy-key",
		},
		status: http.StatusOK,
	})
	samples.record(contractSampleRequest{
		method: http.MethodPut, route: "/v1/model-profiles/{modelID}", auth: true,
		values: map[string]string{"modelID": url.PathEscape(modelProfile.ID)},
		body:   map[string]any{"displayName": "Contract Model v2", "contextWindow": 200000, "maxOutputTokens": 8192},
		status: http.StatusOK,
	})

	// MCP local surface: profile -> immutable version -> binding, all file-backed
	// and never dialing a server. The version id is client-supplied because the
	// file store's default id embeds the profile uuid, which the normalizer does
	// not rewrite inside a composite string.
	mcpProfileCreated := samples.record(contractSampleRequest{
		method: http.MethodPost, route: "/v1/mcp/server-profiles", auth: true,
		body:   map[string]any{"displayName": "Contract MCP Server", "slug": "contract-mcp"},
		status: http.StatusCreated,
	})
	var mcpProfile domain.MCPServerProfile
	decodeData(t, mcpProfileCreated, &mcpProfile)
	mcpVersionCreated := samples.record(contractSampleRequest{
		method: http.MethodPost, route: "/v1/mcp/server-profiles/{profileID}/versions", auth: true,
		values: map[string]string{"profileID": mcpProfile.ID},
		body: map[string]any{
			"id": "contract-mcp-version", "transport": "stdio",
			"executable": "/usr/bin/contract-mcp", "argv": []string{"--serve"},
			"envLiterals": map[string]string{"CONTRACT_MODE": "sample"},
		},
		status: http.StatusCreated,
	})
	var mcpVersion domain.MCPServerProfileVersion
	decodeData(t, mcpVersionCreated, &mcpVersion)
	samples.record(contractSampleRequest{
		method: http.MethodGet, route: "/v1/mcp/server-profiles/{profileID}/versions", auth: true,
		values: map[string]string{"profileID": mcpProfile.ID}, status: http.StatusOK,
	})
	samples.record(contractSampleRequest{
		method: http.MethodGet, route: "/v1/mcp/server-profiles", auth: true, status: http.StatusOK,
	})
	mcpBindingCreated := samples.record(contractSampleRequest{
		method: http.MethodPost, route: "/v1/projects/{projectID}/mcp/bindings", auth: true,
		values: projectRoute,
		body: map[string]any{
			"profileVersionId": mcpVersion.ID, "desiredEnabled": true,
			"required": false, "selectedRemoteToolNames": []string{},
		},
		status: http.StatusCreated,
	})
	var mcpBinding domain.MCPProjectBinding
	decodeData(t, mcpBindingCreated, &mcpBinding)
	samples.record(contractSampleRequest{
		method: http.MethodPatch, route: "/v1/projects/{projectID}/mcp/bindings/{bindingID}", auth: true,
		values: map[string]string{"projectID": project.Project.ID, "bindingID": mcpBinding.ID},
		body:   map[string]any{"desiredEnabled": false, "selectedRemoteToolNames": []string{"contract_tool"}},
		status: http.StatusOK,
	})
	samples.record(contractSampleRequest{
		method: http.MethodGet, route: "/v1/projects/{projectID}/mcp/bindings", auth: true,
		values: projectRoute, status: http.StatusOK,
	})
	samples.record(contractSampleRequest{
		method: http.MethodGet, route: "/v1/mcp/bundled-catalog", auth: true, status: http.StatusOK,
	})

	// A disposable project carries the rename and soft-delete samples so the
	// main fixture project stays intact for everything above.
	disposablePath := hostWorkspace(t, server, "contract-disposable")
	disposableCreated := request(t, handler, http.MethodPost, "/v1/projects",
		map[string]any{"name": "contract disposable", "hostPath": disposablePath}, true)
	require.Equal(t, http.StatusCreated, disposableCreated.Code, disposableCreated.Body.String())
	var disposable struct {
		Project domain.Project `json:"project"`
	}
	decodeData(t, disposableCreated, &disposable)
	disposableRoute := map[string]string{"projectID": disposable.Project.ID}
	samples.record(contractSampleRequest{
		method: http.MethodPatch, route: "/v1/projects/{projectID}", auth: true,
		values: disposableRoute, body: map[string]any{"name": "contract disposable renamed"},
		status: http.StatusOK,
	})
	samples.record(contractSampleRequest{
		method: http.MethodDelete, route: "/v1/projects/{projectID}", auth: true,
		values: disposableRoute, status: http.StatusOK,
	})

	// MCP discovery: a project-file candidate declared in .ennote/mcp.json plus
	// the managed profile bound above. Parsing never starts a process or dials
	// a server, and the bundled registry is empty in P1.
	require.NoError(t, os.WriteFile(filepath.Join(hostPath, ".ennote", "mcp.json"),
		[]byte(`{"mcpServers":{"contract-file-mcp":{"type":"stdio","command":"/usr/bin/contract-file-mcp","args":["--serve"]}}}`), 0o644))
	samples.record(contractSampleRequest{
		method: http.MethodGet, route: "/v1/projects/{projectID}/mcp/candidates", auth: true,
		values: projectRoute, status: http.StatusOK,
	})
	samples.record(contractSampleRequest{
		method: http.MethodPost, route: "/v1/projects/{projectID}/mcp/discovery/refresh", auth: true,
		values: projectRoute, status: http.StatusOK,
	})

	samples.record(contractSampleRequest{
		method: http.MethodPost, route: "/v1/skills", auth: true,
		body: map[string]any{
			"id": "contract-created-skill", "name": "Contract Created",
			"description": "fixture skill", "prompt": "Do the contract thing.",
			"allowedTools": []string{},
		},
		status: http.StatusCreated,
	})

	// Agent Packs: inspect is path-only; the install sample is a dry run, so no
	// store is written and the installed list stays empty.
	server.Packs = &packinstall.Service{
		HomeDir: t.TempDir(), Sources: server.GlobalSources, Models: server.Models,
		SkillsRoot: skillRoot, Sessions: server.SessionStores,
		Policies: server.Compactions.Policies, Projects: server.Projects.Files,
		Now: func() time.Time { return time.Date(2026, 10, 27, 12, 0, 0, 0, time.UTC) },
	}
	packDir := hostWorkspace(t, server, "contract-pack")
	require.NoError(t, os.WriteFile(filepath.Join(packDir, "pack.yaml"), []byte(
		"schema_version: 1\nid: contract/pack\nname: Contract Pack\nversion: 1.0.0\n"+
			"heroes:\n  - handle: contract-hero\n    path: heroes/contract-hero/hero.md\n    scope: global\n"), 0o644))
	heroEncoded, err := heroesource.Encode(&heroesource.Document{
		SchemaVersion: 1, Handle: "contract-hero", Name: "Contract Hero", Description: "fixture hero",
		Positioning: "Independent", Icon: "bot", Color: "neutral",
		Model:     heroesource.ModelBinding{Ref: modelProfile.ID, ThinkingEffort: domain.ThinkingDefault, Fallbacks: []string{}},
		Skills:    []heroesource.SkillBinding{},
		Authority: domain.HeroAuthorityReadOnly, PermissionCeiling: domain.PermissionDiscuss,
		AllowedTools: []string{"read", "grep"},
		Context: heroesource.ContextPolicy{DefaultMode: domain.HeroContextTask,
			AllowedModes: []domain.HeroContextMode{domain.HeroContextTask}},
		Delegation: heroesource.DelegationPolicy{Admission: domain.DelegationAutoWithinBudget,
			AllowedCallerKinds: []string{"host"}, AllowedStrategies: []string{"single"},
			MaxInvocationsPerParentRun: 4, MaxConcurrentInstances: 1,
			BudgetCeiling: heroesource.DelegationBudgetCeiling{MaxModelCalls: 4, MaxToolCalls: 8,
				MaxTotalTokens: 20000, MaxOutputTokens: 4000, MaxCostUSDMicros: 100000, MaxWallTimeMS: 120000}},
		OutputContract: "text-v1", MaxLoopIterations: 8, Prompt: "Follow the contract hero instructions.",
	})
	require.NoError(t, err)
	require.NoError(t, os.MkdirAll(filepath.Join(packDir, "heroes", "contract-hero"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(packDir, "heroes", "contract-hero", "hero.md"), heroEncoded, 0o644))
	packSource := map[string]any{"kind": "path", "path": packDir}
	samples.record(contractSampleRequest{
		method: http.MethodPost, route: "/v1/packs/inspect", auth: true,
		body: map[string]any{"source": packSource}, status: http.StatusOK,
	})
	samples.record(contractSampleRequest{
		method: http.MethodPost, route: "/v1/packs/install", auth: true,
		body: map[string]any{"source": packSource, "dryRun": true}, status: http.StatusOK,
	})
	samples.record(contractSampleRequest{
		method: http.MethodGet, route: "/v1/packs", auth: true, status: http.StatusOK,
	})

	// Image attachment upload: the only multipart route, so the sample carries a
	// raw body. A 1x1 PNG keeps sizeBytes/width/height constant. The Session is
	// named in the query, so Handler scopes the request the way production does —
	// no rebinding of Artifacts by hand, which is what let a zero-value Service
	// reach the handler unnoticed.
	pngBytes, err := base64.StdEncoding.DecodeString(
		"iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mP8z8BQDwAEhQGAhKmMIQAAAABJRU5ErkJggg==")
	require.NoError(t, err)
	var imageBody bytes.Buffer
	imageWriter := multipart.NewWriter(&imageBody)
	imagePart, err := imageWriter.CreateFormFile("file", "contract.png")
	require.NoError(t, err)
	_, err = imagePart.Write(pngBytes)
	require.NoError(t, err)
	require.NoError(t, imageWriter.Close())
	samples.record(contractSampleRequest{
		method: http.MethodPost, route: "/v1/projects/{projectID}/attachments/images", auth: true,
		values: projectRoute, rawBody: imageBody.Bytes(),
		query:  map[string]string{"sessionId": inspectionSessionBody.ID},
		header: map[string]string{"Content-Type": imageWriter.FormDataContentType()},
		status: http.StatusCreated,
	})

	// Graph Builder: production wires DB=nil (file threads), and a CompleteFunc
	// stub stands in for the model so the proposal path runs offline. Apply
	// rewrites the qc graph; no later sample reads it again.
	server.GraphBuilder = &graphbuilder.Service{
		Sources: server.GlobalSources,
		Completer: graphbuilder.CompleteFunc(func(context.Context, string, string, string) (string, error) {
			return `{"message":"Add a contract task.","operations":[{"kind":"upsert_task","taskId":"contract-task","task":{"name":"Contract Task","model":"contract/contract-model","thinking":"high","skills":[],"goal":"Do the contract thing."}}]}`, nil
		}),
	}
	handler = server.Handler()
	samples.handler = handler
	graphRoute := map[string]string{"graphID": "qc"}
	samples.record(contractSampleRequest{
		method: http.MethodGet, route: "/v1/graphs/{graphID}/builder", auth: true,
		values: graphRoute, status: http.StatusOK,
	})
	builderSent := samples.record(contractSampleRequest{
		method: http.MethodPost, route: "/v1/graphs/{graphID}/builder/messages", auth: true,
		values: graphRoute,
		body:   map[string]any{"modelProfileId": modelProfile.ID, "instruction": "Add a contract task."},
		status: http.StatusCreated,
	})
	var builderThread graphbuilder.Thread
	decodeData(t, builderSent, &builderThread)
	require.NotNil(t, builderThread.Proposal)
	samples.record(contractSampleRequest{
		method: http.MethodPost, route: "/v1/graphs/{graphID}/builder/proposals/{proposalID}/apply", auth: true,
		values: map[string]string{"graphID": "qc", "proposalID": builderThread.Proposal.ID},
		status: http.StatusOK,
	})

	// Hero Builder: file-backed creation threads; a CompleteFunc stub returns a
	// full valid draft so the proposal path runs offline. There is no apply
	// endpoint (Continue is a client-side seed into the Hero form), so only
	// create/get/send are sampled.
	server.HeroBuilder = &herobuilder.Service{
		Sources: server.GlobalSources,
		Completer: herobuilder.CompleteFunc(func(context.Context, string, string, string) (string, error) {
			document := &heroesource.Document{
				SchemaVersion: 1, Handle: "contract-reviewer", Name: "Contract Reviewer", Description: "Reviews a change",
				Positioning: "Use after a change is ready.", Icon: "bot", Color: "neutral",
				Model:  heroesource.ModelBinding{Ref: "anthropic/claude-sonnet-4", ThinkingEffort: domain.ThinkingDefault, Fallbacks: []string{}},
				Skills: []heroesource.SkillBinding{}, Authority: domain.HeroAuthorityReadOnly, PermissionCeiling: domain.PermissionDiscuss,
				AllowedTools:   []string{"read", "grep"},
				Context:        heroesource.ContextPolicy{DefaultMode: domain.HeroContextRoom, AllowedModes: []domain.HeroContextMode{domain.HeroContextRoom, domain.HeroContextTask}},
				Delegation:     heroesource.DelegationPolicy{Admission: domain.DelegationAutoWithinBudget, AllowedCallerKinds: []string{"host"}, AllowedStrategies: []string{"single"}, MaxInvocationsPerParentRun: 4, MaxConcurrentInstances: 2, BudgetCeiling: heroesource.DelegationBudgetCeiling{MaxModelCalls: 4, MaxToolCalls: 8, MaxTotalTokens: 20000, MaxOutputTokens: 4000, MaxCostUSDMicros: 100000, MaxWallTimeMS: 120000}},
				OutputContract: "text-v1", MaxLoopIterations: 8, Prompt: "Review evidence independently.",
			}
			encoded, _ := json.Marshal(struct {
				Message  string                `json:"message"`
				Document *heroesource.Document `json:"document"`
			}{Message: "Drafted a reviewer.", Document: document})
			return string(encoded), nil
		}),
	}
	handler = server.Handler()
	samples.handler = handler
	heroBuilderCreated := samples.record(contractSampleRequest{
		method: http.MethodPost, route: "/v1/global-heroes/builder/threads", auth: true, status: http.StatusCreated,
	})
	var heroBuilderThread herobuilder.Thread
	decodeData(t, heroBuilderCreated, &heroBuilderThread)
	heroBuilderRoute := map[string]string{"threadID": heroBuilderThread.ID}
	samples.record(contractSampleRequest{
		method: http.MethodGet, route: "/v1/global-heroes/builder/threads/{threadID}", auth: true,
		values: heroBuilderRoute, status: http.StatusOK,
	})
	samples.record(contractSampleRequest{
		method: http.MethodPost, route: "/v1/global-heroes/builder/threads/{threadID}/messages", auth: true,
		values: heroBuilderRoute,
		body:   map[string]any{"modelProfileId": modelProfile.ID, "instruction": "Draft a code reviewer."},
		status: http.StatusCreated,
	})

	// Binding from a project-file candidate: the materialized version id is a
	// "<uuid>@v000001" composite, normalised by volatileVersionID.
	samples.record(contractSampleRequest{
		method: http.MethodPost, route: "/v1/projects/{projectID}/mcp/bindings/from-candidate", auth: true,
		values: projectRoute,
		body:   map[string]any{"slug": "contract-file-mcp", "sourceKind": "project_file", "transport": "stdio"},
		status: http.StatusCreated,
	})

	// Browse-connection failures: the bound stdio executable does not exist, so
	// fork/exec fails with a constant ENOENT message on every Linux host.
	bindingRoute := map[string]string{"projectID": project.Project.ID, "bindingID": mcpBinding.ID}
	samples.record(contractSampleRequest{
		method: http.MethodPost, route: "/v1/projects/{projectID}/mcp/bindings/{bindingID}/test", auth: true,
		values: bindingRoute, status: http.StatusBadGateway,
	})
	samples.record(contractSampleRequest{
		method: http.MethodGet, route: "/v1/projects/{projectID}/mcp/bindings/{bindingID}/catalog", auth: true,
		values: bindingRoute, status: http.StatusBadGateway,
	})
	samples.record(contractSampleRequest{
		method: http.MethodPost, route: "/v1/projects/{projectID}/mcp/bindings/{bindingID}/catalog/refresh", auth: true,
		values: bindingRoute, status: http.StatusBadGateway,
	})

	// Graph Run start: the freeze path runs offline with OnRunStarted=nil (no
	// orchestrator, no Provider call). The qc-check Hero's model ref
	// "anthropic/claude-sonnet-4" is the profile the Hero fixture created above.
	server.GraphRuns = &graphrun.Service{
		Sources: server.GlobalSources, Models: server.Models,
		Sessions: server.SessionStores, Projects: server.Projects.Files,
	}
	samples.record(contractSampleRequest{
		method: http.MethodPost, route: "/v1/graphs/{graphID}/runs", auth: true,
		values: graphRoute,
		body: map[string]any{
			"sessionId": inspectionSessionBody.ID,
			"inputs":    map[string]any{}, "vars": map[string]any{},
		},
		status: http.StatusCreated,
	})

	// Coordination ledger: the write surface plus the derived board. The board
	// sample carries a real card (a Commitment with one Assignment pointing at the
	// turn's Run) so the element types are checked, not an empty array. A second
	// Commitment is seeded through the repo (not a sample) to exercise drop without
	// recording createCommitment twice.
	createdCommitment := samples.record(contractSampleRequest{
		method: http.MethodPost, route: "/v1/commitments", auth: true, status: http.StatusCreated,
		body: map[string]any{
			"projectId": project.Project.ID, "sessionId": session.ID,
			"title": "contract ledger", "acceptance": "board renders",
		},
	})
	var commitment domain.Commitment
	decodeData(t, createdCommitment, &commitment)
	require.NotEmpty(t, commitment.ID)
	commitmentRoute := map[string]string{"commitmentID": commitment.ID}
	samples.record(contractSampleRequest{
		method: http.MethodPost, route: "/v1/commitments/{commitmentID}/accept", auth: true,
		values: commitmentRoute, status: http.StatusOK,
	})
	createdAssignment := samples.record(contractSampleRequest{
		method: http.MethodPost, route: "/v1/commitments/{commitmentID}/assignments", auth: true,
		values: commitmentRoute, status: http.StatusCreated,
		body: map[string]any{
			"projectId": project.Project.ID, "sessionId": session.ID,
			"goal": "run the suite", "acceptance": "board renders",
			"target": map[string]any{"kind": "run", "id": submission.Run.ID},
		},
	})
	var assignment domain.Assignment
	decodeData(t, createdAssignment, &assignment)
	require.NotEmpty(t, assignment.ID)
	samples.record(contractSampleRequest{
		method: http.MethodPost, route: "/v1/leases", auth: true, status: http.StatusCreated,
		body: map[string]any{
			"assignmentId": assignment.ID, "source": "standing-approval:contract",
			"scope": "workspace:read", "expiresAt": time.Now().UTC().Add(time.Hour).Format(time.RFC3339Nano),
			"revocableEpoch": 1, "provenance": "user",
		},
	})
	samples.record(contractSampleRequest{
		method: http.MethodGet, route: "/v1/board", auth: true,
		query: map[string]string{"projectId": project.Project.ID}, status: http.StatusOK,
	})
	samples.record(contractSampleRequest{
		method: http.MethodPost, route: "/v1/commitments/{commitmentID}/close", auth: true,
		values: commitmentRoute, status: http.StatusOK,
		body: map[string]any{"evidence": map[string]any{"report": "artifact-contract"}},
	})
	dropped := domain.Commitment{
		ID: newID(), ProjectID: project.Project.ID, SessionID: session.ID,
		Title: "dropped ledger", Acceptance: "n/a", State: domain.CommitmentProposed,
		CreatedAt: time.Now().UTC(),
	}
	require.NoError(t, store.NewCoordinationRepo(server.Coordination).CreateCommitment(context.Background(), dropped))
	samples.record(contractSampleRequest{
		method: http.MethodPost, route: "/v1/commitments/{commitmentID}/drop", auth: true,
		values: map[string]string{"commitmentID": dropped.ID}, status: http.StatusOK,
	})

	if os.Getenv(contractSampleUpdateEnv) != "1" {
		samples.assertNoOrphans()
	}
}
