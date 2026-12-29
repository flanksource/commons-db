package commands

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/flanksource/clicky/api"
	"github.com/flanksource/clicky/formatters"
	dbcontext "github.com/flanksource/commons-db/context"
	"github.com/flanksource/commons-db/plugin/fixturestep"
	"github.com/flanksource/commons-db/projections"
)

// ProjectionStep is the name query serves the `projection` fixture step under:
// a link to it on $PATH is what adds the step to gavel.
const ProjectionStep = "fixture-projection"

//go:embed projection_step.schema.json
var projectionStepSchema []byte

// ServeProjectionStep answers a fixture host on stdin and stdout.
func ServeProjectionStep(ctx context.Context, options Options) error {
	step := &projectionStep{options: options, runners: map[string]*projectionProfiles{}}
	return errors.Join(fixturestep.Serve(ctx, step), step.close())
}

// projectionStep runs projections as steps, keeping one query application open
// for each directory of profiles they read.
type projectionStep struct {
	options Options

	mu      sync.Mutex
	runners map[string]*projectionProfiles
}

type projectionStepConfig struct {
	Paths    []string       `json:"paths"`
	Name     string         `json:"name,omitempty"`
	Action   string         `json:"action,omitempty"`
	DryRun   bool           `json:"dryRun,omitempty"`
	Context  map[string]any `json:"context,omitempty"`
	Profiles string         `json:"profiles,omitempty"`
}

func (s *projectionStep) Info() fixturestep.Info {
	return fixturestep.Info{
		Kind: "projection", Label: "Projection", Icon: "table-2", Version: s.options.BuildInfo.Version, Schema: projectionStepSchema,
		Connections: []fixturestep.ConnectionKey{{Key: "connection"}},
	}
}

func (s *projectionStep) Execute(ctx context.Context, request fixturestep.ExecuteRequest, run fixturestep.Run) (fixturestep.Outcome, error) {
	var config projectionStepConfig
	if err := json.Unmarshal(request.Config, &config); err != nil {
		return fixturestep.Outcome{}, fmt.Errorf("projection step %s: %w", request.Step, err)
	}
	for i, path := range config.Paths {
		config.Paths[i] = from(request.FixtureDir, path)
	}
	docs, err := projections.Load(projections.LoadOptions{Paths: config.Paths, Name: config.Name})
	if err != nil {
		return fixturestep.Outcome{}, err
	}
	switch config.Action {
	case "verify":
		return verifyStep(docs)
	case "", "apply":
	default:
		return fixturestep.Outcome{}, fmt.Errorf("projection step %s: action %q is neither apply nor verify", request.Step, config.Action)
	}
	options, err := s.applyOptions(request, config)
	if err != nil {
		return fixturestep.Outcome{}, err
	}
	return applyStep(dbcontext.NewContext(ctx), docs, options, run)
}

func from(dir, path string) string {
	if filepath.IsAbs(path) {
		return path
	}
	return filepath.Join(dir, path)
}

func (s *projectionStep) applyOptions(request fixturestep.ExecuteRequest, config projectionStepConfig) (projections.Options, error) {
	profilesDir, err := profilesBeside(request.FixtureDir, config.Profiles)
	if err != nil {
		return projections.Options{}, err
	}
	options := projections.Options{Context: maps.Clone(config.Context), DryRun: config.DryRun, Profiles: s.profiles(profilesDir)}
	connection, given := request.Connections["connection"]
	if !given {
		return options, nil
	}
	if connection.Reference == "" {
		return options, fmt.Errorf("projection step %s: its connection must be a connection:// reference, which profiles are read through", request.Step)
	}
	if _, set := options.Context["name"]; set {
		return options, fmt.Errorf("projection step %s: context.name is set by both connection and context", request.Step)
	}
	if options.Context == nil {
		options.Context = map[string]any{}
	}
	options.Context["name"], options.Connection = connection.Name, connection.Reference
	return options, nil
}

// profilesBeside is the directory config names, or .profiles beside the fixture
// when there is one; "" is the query CLI's own.
func profilesBeside(fixtureDir, config string) (string, error) {
	dir := from(fixtureDir, config)
	if config == "" {
		dir = filepath.Join(fixtureDir, ".profiles")
	}
	info, err := os.Stat(dir)
	switch {
	case config == "" && errors.Is(err, os.ErrNotExist):
		return "", nil
	case err != nil:
		return "", fmt.Errorf("directory of profiles: %w", err)
	case !info.IsDir():
		return "", fmt.Errorf("directory of profiles: %s is a file", dir)
	}
	return dir, nil
}

func (s *projectionStep) profiles(dir string) *projectionProfiles {
	s.mu.Lock()
	defer s.mu.Unlock()
	runner, ok := s.runners[dir]
	if !ok {
		options := s.options
		if dir != "" {
			options.Args = append([]string{"--profiles-dir", dir}, options.Args...)
		}
		runner = &projectionProfiles{options: options}
		s.runners[dir] = runner
	}
	return runner
}

func (s *projectionStep) close() error {
	var problems []error
	for _, runner := range s.runners {
		problems = append(problems, runner.close())
	}
	return errors.Join(problems...)
}

func verifyStep(docs []projections.Projection) (fixturestep.Outcome, error) {
	verified, err := projections.Verify(docs)
	if err != nil {
		return fixturestep.Outcome{Status: fixturestep.StatusFailed, Message: err.Error()}, nil
	}
	outputs, err := plain(verified)
	return fixturestep.Outcome{Status: fixturestep.StatusPassed, Outputs: outputs, Message: fmt.Sprintf("%d projections are valid", len(verified.Projections))}, err
}

// applyStep applies docs one after another, reporting each as it ends. One that
// fails fails the step, and leaves the others to run.
func applyStep(ctx dbcontext.Context, docs []projections.Projection, options projections.Options, run fixturestep.Run) (fixturestep.Outcome, error) {
	if !slices.ContainsFunc(docs, func(doc projections.Projection) bool { return doc.Spec.Target != nil }) {
		return fixturestep.Outcome{Status: fixturestep.StatusFailed, Message: "none of the selected projections has a target to apply to"}, nil
	}
	results := []projections.ProjectionApplyResult{}
	for i, doc := range docs {
		if err := run.Progress(fixturestep.Progress{Message: doc.Metadata.Name, Done: i, Total: len(docs)}); err != nil {
			return fixturestep.Outcome{}, err
		}
		applied, err := projections.Apply(ctx, []projections.Projection{doc}, options)
		if ctx.Err() != nil {
			return fixturestep.Outcome{}, ctx.Err()
		}
		// Apply answers a result for a source or target that failed, and only an
		// error for a projection it would not start.
		if err != nil && len(applied) == 0 {
			applied = []projections.ProjectionApplyResult{{Projection: doc.Metadata.Name, Status: "failed", Error: err.Error(), DryRun: options.DryRun}}
		}
		results = append(results, applied...)
		if err := run.Log(applied[0].Summary() + "\n"); err != nil {
			return fixturestep.Outcome{}, err
		}
	}
	return applyOutcome(results)
}

type projectionTotals struct {
	Projections int `json:"projections"`
	Failed      int `json:"failed"`
	Sources     int `json:"sources"`
	Matched     int `json:"matched"`
	Changed     int `json:"changed"`
	Created     int `json:"created"`
	Missing     int `json:"missing"`
	Stale       int `json:"stale"`
	Warnings    int `json:"warnings"`
}

func applyOutcome(results []projections.ProjectionApplyResult) (fixturestep.Outcome, error) {
	outcome := fixturestep.Outcome{Status: fixturestep.StatusPassed}
	totals := projectionTotals{Projections: len(results)}
	var failed []string
	for _, result := range results {
		totals.Sources += result.Sources
		totals.Matched += result.Matched
		totals.Changed += len(result.Changed)
		totals.Created += len(result.Created)
		totals.Missing += len(result.Missing)
		totals.Stale += len(result.Stale)
		totals.Warnings += len(result.Warnings)
		if result.Error != "" {
			failed = append(failed, result.Projection)
		}
		outcome.Findings = append(outcome.Findings, projectionFindings(result)...)
	}
	outcome.Message = fmt.Sprintf("%d projections: %d changed, %d created", totals.Projections, totals.Changed, totals.Created)
	if totals.Failed = len(failed); totals.Failed > 0 {
		outcome.Status = fixturestep.StatusFailed
		outcome.Message = fmt.Sprintf("%d of %d projections failed: %s", totals.Failed, totals.Projections, strings.Join(failed, ", "))
	}
	var err error
	if outcome.Outputs, err = plain(map[string]any{"results": results, "totals": totals}); err != nil {
		return fixturestep.Outcome{}, err
	}
	outcome.View, err = json.Marshal(formatters.NewClickyDocument(api.NewTableFrom(results)))
	return outcome, err
}

// shownIdentities is how many of the entries a finding is about it names; the
// step's outputs have them all.
const shownIdentities = 10

func projectionFindings(result projections.ProjectionApplyResult) []fixturestep.Finding {
	var findings []fixturestep.Finding
	add := func(severity fixturestep.Severity, rule, message string) {
		findings = append(findings, fixturestep.Finding{Severity: severity, Rule: "projection/" + rule, Message: result.Projection + ": " + message, File: result.Target})
	}
	if result.Error != "" {
		add(fixturestep.SeverityError, "failed", result.Error)
	}
	for _, warning := range result.Warnings {
		add(fixturestep.SeverityWarning, "warning", warning.Source+": "+warning.Message)
	}
	for _, left := range []struct {
		rule, what string
		identities []string
	}{
		{"stale", "entries no source matches", result.Stale},
		{"missing", "sources have no entry, and are not created", result.Missing},
	} {
		if len(left.identities) == 0 {
			continue
		}
		named := strings.Join(left.identities[:min(shownIdentities, len(left.identities))], ", ")
		if more := len(left.identities) - shownIdentities; more > 0 {
			named += fmt.Sprintf(" and %d more", more)
		}
		add(fixturestep.SeverityWarning, left.rule, fmt.Sprintf("%d %s: %s", len(left.identities), left.what, named))
	}
	return findings
}

func plain(value any) (map[string]any, error) {
	encoded, err := json.Marshal(value)
	if err != nil {
		return nil, err
	}
	var decoded map[string]any
	return decoded, json.Unmarshal(encoded, &decoded)
}
