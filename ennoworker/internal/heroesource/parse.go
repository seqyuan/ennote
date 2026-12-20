package heroesource

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"regexp"
	"sort"
	"strings"

	"github.com/seqyuan/ennote/ennoworker/internal/domain"
	"gopkg.in/yaml.v3"
)

const maxHeroFileBytes = 128 * 1024

var heroHandlePattern = regexp.MustCompile(`^[a-z][a-z0-9_-]{1,31}$`)

// ValidHandle reports whether handle matches the Hero handle rule. Exported so
// the Hero Builder can derive and repair a handle before write validation.
func ValidHandle(handle string) bool { return heroHandlePattern.MatchString(handle) }

type ModelBinding struct {
	Ref            string                `json:"ref" yaml:"ref"`
	ThinkingEffort domain.ThinkingEffort `json:"thinkingEffort" yaml:"thinkingEffort"`
	Fallbacks      []string              `json:"fallbacks" yaml:"fallbacks"`
}

// Authority is the Hero source-level write authority. It is deliberately not
// domain.HeroAuthority: portable Hero files and the Worker API spell the
// mutation authority "write_workspace", while the frozen HeroDefinition uses
// "mutation".
//
// Authority is validated but never rewritten: Hero revisions are immutable and
// digest-verified, so normalizing an existing field would change the digest of
// revisions written before this type existed. Domain maps every accepted value
// onto the internal vocabulary.
type Authority string

const (
	AuthorityReadOnly       Authority = "read_only"
	AuthorityWriteWorkspace Authority = "write_workspace"
	// AuthorityMutation is the internal spelling, accepted for Heroes authored
	// against the frozen HeroDefinition contract before "write_workspace" was
	// documented. It carries exactly the same authority.
	AuthorityMutation Authority = "mutation"
)

// Domain maps the source authority onto the internal Hero authority. An
// omitted authority fails closed to read_only.
func (a Authority) Domain() domain.HeroAuthority {
	switch a {
	case AuthorityWriteWorkspace, AuthorityMutation:
		return domain.HeroAuthorityMutation
	default:
		return domain.HeroAuthorityReadOnly
	}
}

// AdmissionDeny is the portable Hero-file spelling of a denied delegation
// admission, as documented by the OpenAPI contract and emitted by the Hero
// editor. The internal domain vocabulary spells the same state "denied"
// (domain.DelegationDenied).
const AdmissionDeny domain.DelegationAdmission = "deny"

// AdmissionDomain maps a portable Hero-file admission onto the internal domain
// vocabulary so a Hero authored with the documented wire value is enforced
// exactly like one written with the internal spelling. Unrecognized values pass
// through unchanged so fail-closed consumers still reject them.
func AdmissionDomain(value domain.DelegationAdmission) domain.DelegationAdmission {
	if value == AdmissionDeny {
		return domain.DelegationDenied
	}
	return value
}

type SkillBinding struct {
	ID   string               `json:"id" yaml:"id"`
	Mode domain.HeroSkillMode `json:"mode" yaml:"mode"`
}

type ContextPolicy struct {
	DefaultMode            domain.HeroContextMode       `json:"defaultMode" yaml:"defaultMode"`
	AllowedModes           []domain.HeroContextMode     `json:"allowedModes" yaml:"allowedModes"`
	OwnExecutionContinuity domain.HeroPrivateContinuity `json:"ownExecutionContinuity" yaml:"ownExecutionContinuity"`
}

type DelegationBudgetCeiling struct {
	MaxModelCalls    int   `json:"maxModelCalls" yaml:"maxModelCalls"`
	MaxToolCalls     int   `json:"maxToolCalls" yaml:"maxToolCalls"`
	MaxTotalTokens   int64 `json:"maxTotalTokens" yaml:"maxTotalTokens"`
	MaxOutputTokens  int64 `json:"maxOutputTokens" yaml:"maxOutputTokens"`
	MaxCostUSDMicros int64 `json:"maxCostUsdMicros" yaml:"maxCostUsdMicros"`
	MaxWallTimeMS    int64 `json:"maxWallTimeMs" yaml:"maxWallTimeMs"`
}

type DelegationPolicy struct {
	Admission                  domain.DelegationAdmission `json:"admission" yaml:"admission"`
	AllowedCallerKinds         []string                   `json:"allowedCallerKinds" yaml:"allowedCallerKinds"`
	AllowedStrategies          []string                   `json:"allowedStrategies" yaml:"allowedStrategies"`
	MaxInvocationsPerParentRun int                        `json:"maxInvocationsPerParentRun" yaml:"maxInvocationsPerParentRun"`
	MaxConcurrentInstances     int                        `json:"maxConcurrentInstances" yaml:"maxConcurrentInstances"`
	BudgetCeiling              DelegationBudgetCeiling    `json:"budgetCeiling" yaml:"budgetCeiling"`
}

type Document struct {
	SchemaVersion     int                   `json:"schemaVersion" yaml:"schemaVersion"`
	Handle            string                `json:"handle" yaml:"handle"`
	Name              string                `json:"name" yaml:"name"`
	Description       string                `json:"description" yaml:"description"`
	Positioning       string                `json:"positioning" yaml:"positioning"`
	Icon              string                `json:"icon" yaml:"icon"`
	Color             string                `json:"color" yaml:"color"`
	Model             ModelBinding          `json:"model" yaml:"model"`
	Skills            []SkillBinding        `json:"skills" yaml:"skills"`
	Authority         Authority             `json:"authority" yaml:"authority"`
	PermissionCeiling domain.PermissionMode `json:"permissionCeiling" yaml:"permissionCeiling"`
	AllowedTools      []string              `json:"allowedTools" yaml:"allowedTools"`
	// AcceptanceKinds restricts which acceptance leaf kinds a Graph task may
	// declare when it runs this Hero. Absent/empty means "the kernel's whole
	// vocabulary", which is what keeps every Hero written before this field
	// existed publishing the graphs it always published.
	AcceptanceKinds []string         `json:"acceptanceKinds,omitempty" yaml:"acceptanceKinds,omitempty"`
	Context         ContextPolicy    `json:"context" yaml:"context"`
	Delegation      DelegationPolicy `json:"delegation" yaml:"delegation"`
	OutputContract  string           `json:"outputContract" yaml:"outputContract"`
	// ReportContract is the enforceable shape of the Hero's report. Absent
	// means the Hero promises nothing a machine can check beyond the
	// outputContract label, which is what keeps every Hero written before the
	// field existed digesting and encoding exactly as it did.
	ReportContract    *domain.HeroReportContract `json:"reportContract,omitempty" yaml:"reportContract,omitempty"`
	MaxLoopIterations int                        `json:"maxLoopIterations" yaml:"maxLoopIterations"`
	Prompt            string                     `json:"prompt" yaml:"-"`
}

func Parse(data []byte) (*Document, error) {
	if len(data) > maxHeroFileBytes {
		return nil, fmt.Errorf("Hero file exceeds 128 KiB")
	}
	normalized := bytes.ReplaceAll(data, []byte("\r\n"), []byte("\n"))
	if !bytes.HasPrefix(normalized, []byte("---\n")) {
		return nil, fmt.Errorf("Hero file requires an opening frontmatter delimiter")
	}
	closing := bytes.Index(normalized[4:], []byte("\n---\n"))
	if closing < 0 {
		return nil, fmt.Errorf("Hero file requires a closing frontmatter delimiter")
	}
	closing += 4
	frontmatter := normalized[4:closing]
	body := normalized[closing+5:]
	body = bytes.TrimSuffix(body, []byte("\n"))
	if len(bytes.TrimSpace(body)) == 0 || len(body) > 65536 {
		return nil, fmt.Errorf("Hero prompt must contain 1 to 65536 bytes")
	}

	var document Document
	decoder := yaml.NewDecoder(bytes.NewReader(frontmatter))
	decoder.KnownFields(true)
	if err := decoder.Decode(&document); err != nil {
		return nil, fmt.Errorf("parse Hero frontmatter: %w", err)
	}
	var trailing any
	if err := decoder.Decode(&trailing); err != io.EOF {
		if err == nil {
			return nil, fmt.Errorf("Hero frontmatter must contain one YAML document")
		}
		return nil, fmt.Errorf("parse Hero frontmatter: %w", err)
	}
	document.Prompt = string(body)
	if err := normalizeAndValidate(&document); err != nil {
		return nil, err
	}
	return &document, nil
}

func Encode(document *Document) ([]byte, error) {
	if document == nil {
		return nil, fmt.Errorf("Hero source document is required")
	}
	copy := *document
	copy.Model.Fallbacks = append([]string(nil), document.Model.Fallbacks...)
	copy.Skills = append([]SkillBinding(nil), document.Skills...)
	copy.AllowedTools = append([]string(nil), document.AllowedTools...)
	copy.AcceptanceKinds = append([]string(nil), document.AcceptanceKinds...)
	copy.Context.AllowedModes = append([]domain.HeroContextMode(nil), document.Context.AllowedModes...)
	copy.Delegation.AllowedCallerKinds = append([]string(nil), document.Delegation.AllowedCallerKinds...)
	copy.Delegation.AllowedStrategies = append([]string(nil), document.Delegation.AllowedStrategies...)
	copy.ReportContract = domain.CloneHeroReportContract(document.ReportContract)
	if err := normalizeAndValidate(&copy); err != nil {
		return nil, err
	}
	prompt := copy.Prompt
	copy.Prompt = ""
	frontmatter, err := yaml.Marshal(&copy)
	if err != nil {
		return nil, fmt.Errorf("encode Hero frontmatter: %w", err)
	}
	return []byte("---\n" + string(frontmatter) + "---\n" + prompt + "\n"), nil
}

func SourceDigest(document *Document) (string, error) {
	if document == nil {
		return "", fmt.Errorf("Hero source document is required")
	}
	copy := *document
	copy.Model.Fallbacks = append([]string(nil), document.Model.Fallbacks...)
	copy.Skills = append([]SkillBinding(nil), document.Skills...)
	copy.AllowedTools = append([]string(nil), document.AllowedTools...)
	copy.AcceptanceKinds = append([]string(nil), document.AcceptanceKinds...)
	copy.Context.AllowedModes = append([]domain.HeroContextMode(nil), document.Context.AllowedModes...)
	copy.Delegation.AllowedCallerKinds = append([]string(nil), document.Delegation.AllowedCallerKinds...)
	copy.Delegation.AllowedStrategies = append([]string(nil), document.Delegation.AllowedStrategies...)
	copy.ReportContract = domain.CloneHeroReportContract(document.ReportContract)
	if err := normalizeAndValidate(&copy); err != nil {
		return "", err
	}
	encoded, err := json.Marshal(copy)
	if err != nil {
		return "", fmt.Errorf("encode Hero source: %w", err)
	}
	digest := sha256.Sum256(encoded)
	return "sha256:" + hex.EncodeToString(digest[:]), nil
}

func normalizeAndValidate(document *Document) error {
	document.Handle = strings.TrimSpace(document.Handle)
	document.Name = strings.TrimSpace(document.Name)
	document.Description = strings.TrimSpace(document.Description)
	document.Positioning = strings.TrimSpace(document.Positioning)
	document.Icon = strings.TrimSpace(document.Icon)
	document.Color = strings.TrimSpace(document.Color)
	document.Model.Ref = strings.TrimSpace(document.Model.Ref)
	document.OutputContract = strings.TrimSpace(document.OutputContract)
	if document.SchemaVersion != 1 {
		return fmt.Errorf("Hero schemaVersion must be 1")
	}
	if !heroHandlePattern.MatchString(document.Handle) {
		return fmt.Errorf("Hero handle must match %s", heroHandlePattern.String())
	}
	if document.Name == "" {
		return fmt.Errorf("Hero name is required")
	}
	if document.Icon == "" {
		document.Icon = "bot"
	}
	if document.Color == "" {
		document.Color = "neutral"
	}
	// Authority is validated but never rewritten so SourceDigest stays stable
	// across the introduction of the Authority type. An omitted value is
	// accepted for legacy files and fails closed to read_only in Domain.
	switch document.Authority {
	case "", AuthorityReadOnly, AuthorityWriteWorkspace, AuthorityMutation:
	default:
		return fmt.Errorf("unsupported Hero authority %q", document.Authority)
	}
	if err := validateModelRef(document.Model.Ref); err != nil {
		return fmt.Errorf("model.ref: %w", err)
	}
	if document.Model.ThinkingEffort == "" {
		document.Model.ThinkingEffort = domain.ThinkingDefault
	}
	for index := range document.Model.Fallbacks {
		document.Model.Fallbacks[index] = strings.TrimSpace(document.Model.Fallbacks[index])
		if err := validateModelRef(document.Model.Fallbacks[index]); err != nil {
			return fmt.Errorf("model.fallbacks[%d]: %w", index, err)
		}
	}
	document.Model.Fallbacks = sortedUnique(document.Model.Fallbacks)

	seenSkills := make(map[string]bool, len(document.Skills))
	for index := range document.Skills {
		document.Skills[index].ID = strings.TrimSpace(document.Skills[index].ID)
		if document.Skills[index].ID == "" {
			return fmt.Errorf("skill id is required")
		}
		if seenSkills[document.Skills[index].ID] {
			return fmt.Errorf("duplicate skill %q", document.Skills[index].ID)
		}
		seenSkills[document.Skills[index].ID] = true
		switch document.Skills[index].Mode {
		case domain.HeroSkillPreload, domain.HeroSkillAvailable:
		default:
			return fmt.Errorf("unsupported skill mode %q", document.Skills[index].Mode)
		}
	}
	sort.Slice(document.Skills, func(i, j int) bool { return document.Skills[i].ID < document.Skills[j].ID })
	document.AllowedTools = trimSortedUnique(document.AllowedTools)
	// The leaf vocabulary is checked at write time only (ValidateForWrite): the
	// read path must keep loading revisions that a future Worker wrote.
	document.AcceptanceKinds = trimSortedUnique(document.AcceptanceKinds)
	if document.Context.DefaultMode != "" && !heroContextModes[document.Context.DefaultMode] {
		return fmt.Errorf("unsupported context defaultMode %q", document.Context.DefaultMode)
	}
	for index := range document.Context.AllowedModes {
		if !heroContextModes[document.Context.AllowedModes[index]] {
			return fmt.Errorf("unsupported context allowedModes[%d] %q", index, document.Context.AllowedModes[index])
		}
	}
	sort.Slice(document.Context.AllowedModes, func(i, j int) bool {
		return document.Context.AllowedModes[i] < document.Context.AllowedModes[j]
	})
	document.Delegation.AllowedCallerKinds = trimSortedUnique(document.Delegation.AllowedCallerKinds)
	document.Delegation.AllowedStrategies = trimSortedUnique(document.Delegation.AllowedStrategies)
	// ReportContract is normalized but never rejected here: this runs on the READ
	// path, so a revision published by a future Worker must stay loadable. The
	// rules a reader may skip live in ValidateForWrite.
	normalizeReportContract(document.ReportContract)
	return nil
}

// normalizeReportContract canonicalises the required payload keys: trimmed,
// empty entries dropped, sorted, duplicates collapsed. Sorting and deduping make
// the frozen definition and the source digest independent of the author's
// ordering, so two Heroes that require the same keys are the same Hero.
func normalizeReportContract(contract *domain.HeroReportContract) {
	if contract == nil {
		return
	}
	contract.PayloadFields = trimSortedUnique(contract.PayloadFields)
}

// heroContextModes is the accepted Hero execution-context vocabulary. A Hero is
// only invokable in the modes it declares: task_only is required to run as a
// delegated child, reply to be addressed with reply_to, and room/fresh for
// direct Host invocation.
var heroContextModes = map[domain.HeroContextMode]bool{
	domain.HeroContextRoom: true, domain.HeroContextReply: true,
	domain.HeroContextFresh: true, domain.HeroContextTask: true,
}

func validateModelRef(ref string) error {
	if _, _, err := domain.SplitPortableModelRef(ref); err != nil {
		return fmt.Errorf("must use provider-name/model-name")
	}
	return nil
}

func sortedUnique(values []string) []string {
	result := append([]string(nil), values...)
	sort.Strings(result)
	if len(result) == 0 {
		return []string{}
	}
	write := 1
	for read := 1; read < len(result); read++ {
		if result[read] != result[write-1] {
			result[write] = result[read]
			write++
		}
	}
	return result[:write]
}

func trimSortedUnique(values []string) []string {
	trimmed := make([]string, 0, len(values))
	for _, value := range values {
		if value = strings.TrimSpace(value); value != "" {
			trimmed = append(trimmed, value)
		}
	}
	return sortedUnique(trimmed)
}
