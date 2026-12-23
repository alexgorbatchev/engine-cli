package acquire

import (
	"bytes"
	"cmp"
	"context"
	"fmt"
	"maps"
	"slices"

	"github.com/alexgorbatchev/engine-cli/internal/progress"
	"github.com/alexgorbatchev/godeps/v2"
)

// managedApp names the godeps-managed tool directory ($XDG_DATA_HOME/engine-cli/bin).
const managedApp = "engine-cli"

const releaseOwner = "alexgorbatchev"

const (
	agentAskTool       = "agent-ask-cli" // Engine tool identifier used by clients.
	agentAskExecutable = "agent-ask"
)

// requirement is the oldest release providing the machine interfaces Engine
// consumes, and the repository that publishes the tool's releases. Fetch Track
// 1.12.1 is the first release whose quality verdict (meets_minimum and
// low_quality_reasons) applies the 145 kbps Opus floor, which nominal 160 kbps
// VBR reaches, on top of the measured cutoff; 1.12.0 compared Opus averages
// with 160 kbps. Tag Track 1.6.0 is the first that reports how an
// online lookup ended, so a file name is never mistaken for a match.
type requirement struct {
	minVersion string
	repo       string
	binary     string
}

func (r requirement) executable(tool string) string {
	return cmp.Or(r.binary, tool)
}

var requirements = map[string]requirement{
	agentAskTool:  {minVersion: "2.0.0", repo: "agent-ask-cli", binary: agentAskExecutable},
	"fetch-track": {minVersion: "1.12.1", repo: "fetch-track-cli"},
	"fetch-mix":   {minVersion: "2.1.4", repo: "fetch-mix-cli"},
	"tag-track":   {minVersion: "1.6.0", repo: "tag-track-cli"},
}

// UseManagedTools selects satisfying external or managed releases at startup.
func UseManagedTools(ctx context.Context) error {
	return (Client{}).managedTools().InitManagedPath(ctx)
}

// Every installation refreshes PATH using all requirements: managed executables
// share a directory, so selecting one alone can hide another required release.
func (c Client) managedTools() *godeps.Manager {
	return c.toolManager(slices.Sorted(maps.Keys(requirements))...)
}

func (c Client) toolManager(tools ...string) *godeps.Manager {
	deps := make([]godeps.Dependency, 0, len(tools))
	for _, tool := range tools {
		req := requirements[tool]
		binary := req.executable(tool)
		installer := c.Installer
		if installer == nil {
			installer = godeps.GitHubReleaseGoBinary(releaseOwner, req.repo, binary)
		}
		deps = append(deps, godeps.Dependency{
			Name:       binary,
			MinVersion: req.minVersion,
			InstallURL: "https://github.com/" + releaseOwner + "/" + req.repo,
			Installer:  installer,
		})
	}
	runner := godeps.DefaultRunner
	if c.Runner != nil {
		runner = godeps.CommandRunner(c.Runner)
	}
	return godeps.New(godeps.Config{AppName: managedApp, Runner: runner, Dependencies: deps})
}

// requirementReport accepts a manager for exactly one tool; Verify's error
// only repeats that report's unsatisfied state.
func requirementReport(ctx context.Context, m *godeps.Manager) godeps.DependencyReport {
	reports, _ := m.Verify(ctx)
	return reports[0]
}

func requirementError(tool string, r godeps.DependencyReport) error {
	if !r.Installed {
		return &progress.Error{Code: "tool_unavailable", Cause: fmt.Errorf("%s is unavailable (%s); install it with `engine-cli tool upgrade %s`", r.Name, r.Error, tool)}
	}
	found := "version " + r.DetectedVersion
	if r.DetectedVersion == "" {
		found = "an unrecognized version"
	}
	return &progress.Error{Code: "tool_outdated", Cause: fmt.Errorf("%s reports %s but requires %s or newer; update it with `engine-cli tool upgrade %s`", r.Name, found, r.MinVersion, tool)}
}

// RequireTool applies the managed-tool requirement for a caller that runs the
// tool through its own process runner instead of this client: it refuses a
// missing or outdated release, or installs or updates it first when
// autoInstall is set. An injected Runner stands in for the tool process, so a
// client with one is not checked, as when the client runs the tool itself.
func (c Client) RequireTool(ctx context.Context, name string, autoInstall bool) error {
	if c.Runner != nil {
		return nil
	}
	return c.installing(autoInstall).requireTool(ctx, name)
}

// RequirePreparedArtwork checks for the narrower cover capability without
// changing the minimum version for ordinary tag operations.
func (c Client) RequirePreparedArtwork(ctx context.Context) error {
	if err := c.RequireTool(ctx, "tag-track", false); err != nil || c.Runner != nil {
		return err
	}
	output, err := runCommand(ctx, "tag-track", "artwork", "embed", "--help")
	if err != nil {
		return err
	}
	if !bytes.Contains(output, []byte("--prepared-artwork")) {
		return &progress.Error{Code: "tool_outdated", Cause: fmt.Errorf("tag-track cannot embed prepared covers; update it with `engine-cli tool upgrade tag-track`")}
	}
	return nil
}

// requireTool refuses to run a managed tool that is missing or older than the
// release providing Engine's machine interfaces. When the caller requested
// auto_install, it installs a missing tool or updates an outdated one first.
func (c Client) requireTool(ctx context.Context, name string) error {
	req, managed := requirements[name]
	if !managed {
		return nil
	}
	m := c.toolManager(name)
	r := requirementReport(ctx, m)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if r.Satisfied {
		return nil
	}
	if !c.autoInstall {
		return requirementError(name, r)
	}
	progress.Emit(ctx, progress.Event{Type: "phase_start", Phase: "tools.install", Subphase: name})
	installer := c.managedTools()
	install := installer.Install
	if r.Installed {
		install = installer.Update
	}
	_, err := verifyInstalled(ctx, m, name, install(ctx, req.executable(name)))
	return err
}

// verifyInstalled classifies an installation's outcome: a failed download, or
// an installed release that still does not meet the requirement.
func verifyInstalled(ctx context.Context, m *godeps.Manager, name string, installErr error) (godeps.DependencyReport, error) {
	if ctx.Err() != nil {
		return godeps.DependencyReport{}, ctx.Err()
	}
	if installErr != nil {
		return godeps.DependencyReport{}, &progress.Error{Code: "tool_install_failed", Cause: fmt.Errorf("installing the latest %s release: %w", name, installErr)}
	}
	r := requirementReport(ctx, m)
	if ctx.Err() != nil {
		return r, ctx.Err()
	}
	if !r.Satisfied {
		return r, requirementError(name, r)
	}
	return r, nil
}
