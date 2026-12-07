// Package prompts embeds and renders versioned Go text/template prompts for
// incident-engine RCA and postmortem synthesis with mandatory Boundary #4 DLP
// scrubbing before any prompt leaves the process.
package prompts

import (
	"bytes"
	"embed"
	"fmt"
	"strings"
	"text/template"

	"github.com/discover-aiops/aiops/pkg/telemetry"
)

// Template version identifiers.
const (
	VersionRCAv1        = "rca_v1"
	VersionPostmortemV1 = "postmortem_v1"
)

//go:embed *.tmpl
var templateFS embed.FS

var funcMap = template.FuncMap{
	"join": strings.Join,
	"default": func(val, fallback string) string {
		if strings.TrimSpace(val) == "" {
			return fallback
		}
		return val
	},
}

var (
	rcaV1Tmpl        = template.Must(template.New("rca_v1.tmpl").Funcs(funcMap).ParseFS(templateFS, "rca_v1.tmpl"))
	postmortemV1Tmpl = template.Must(template.New("postmortem_v1.tmpl").Funcs(funcMap).ParseFS(templateFS, "postmortem_v1.tmpl"))
)

// RAGHitView is a compact view of a Hybrid RAG memory retrieval hit for prompt rendering.
type RAGHitView struct {
	Source  string
	Title   string
	Score   float64
	Excerpt string
}

// RCAPromptData holds the structured inputs rendered into prompts/rca_v1.tmpl.
type RCAPromptData struct {
	IncidentID      string
	Env             string
	Owner           string
	Repo            string
	RootService     string
	Language        string
	SignalSummary   string
	VictimServices  []string
	CausalChain     []string
	DeployTraceID   string
	IncidentTraceID string
	PodSummaries    []string
	Events          []string
	CrashLogs       string
	DriftItems      []string
	ProfilerSource  string
	ProfilerPod     string
	HeapUsedBytes   uint64
	TopHotspots     []string
	ProfilerSummary string
	RAGHits         []RAGHitView
}

// PostmortemPromptData holds structured inputs rendered into prompts/postmortem_v1.tmpl.
type PostmortemPromptData struct {
	IncidentID           string
	Title                string
	Env                  string
	Severity             string
	Status               string
	DetectedAt           string
	ResolvedAt           string
	Owner                string
	Repo                 string
	RootService          string
	Language             string
	FaultCategory        string
	VictimServices       []string
	CausalChain          []string
	Summary              string
	DeployTraceID        string
	IncidentTraceID      string
	RollbackTraceID      string
	RootCauseExplanation string
	ProfilerSource       string
	ProfilerPod          string
	HeapUsedBytes        uint64
	TopHotspots          []string
	RecommendedActions   []string
	RunbookReferences    []string
}

// RenderRCAPrompt renders the versioned rca_v1 template and applies Boundary #4
// DLP scrubbing so no secret or PII can ever enter an LLM prompt.
func RenderRCAPrompt(data RCAPromptData, scrubber *telemetry.Scrubber) (string, error) {
	var buf bytes.Buffer
	if err := rcaV1Tmpl.Execute(&buf, data); err != nil {
		return "", fmt.Errorf("prompts: execute rca_v1: %w", err)
	}
	if scrubber == nil {
		scrubber = telemetry.NewScrubber()
	}
	return scrubber.ScrubWithBoundary(telemetry.BoundaryLLMPrompt, buf.String()), nil
}

// RenderPostmortemPrompt renders the versioned postmortem_v1 template and
// scrubs all output through Boundary #4 DLP.
func RenderPostmortemPrompt(data PostmortemPromptData, scrubber *telemetry.Scrubber) (string, error) {
	var buf bytes.Buffer
	if err := postmortemV1Tmpl.Execute(&buf, data); err != nil {
		return "", fmt.Errorf("prompts: execute postmortem_v1: %w", err)
	}
	if scrubber == nil {
		scrubber = telemetry.NewScrubber()
	}
	return scrubber.ScrubWithBoundary(telemetry.BoundaryLLMPrompt, buf.String()), nil
}

// AvailableVersions returns the embedded versioned prompt template names.
func AvailableVersions() []string {
	return []string{VersionRCAv1, VersionPostmortemV1}
}
