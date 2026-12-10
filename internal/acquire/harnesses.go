package acquire

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/alexgorbatchev/engine-cli/internal/progress"
)

// HarnessObservation reports one AI application's host install and sign-in state.
type HarnessObservation struct {
	Installed bool
	Version   string
	SignedIn  bool
}

// HarnessModel describes one model offered by an AI cleanup application and its
// supported reasoning effort and thinking mode options.
type HarnessModel struct {
	ID            string   `json:"id"`
	Label         string   `json:"label"`
	Efforts       []string `json:"efforts"`
	ThinkingModes []string `json:"thinking_modes"`
}

// HarnessStatus reports readiness and selectable options for Codex or Claude Code.
type HarnessStatus struct {
	ID                   string         `json:"id"`
	Name                 string         `json:"name"`
	Installed            bool           `json:"installed"`
	Version              string         `json:"version,omitempty"`
	SignedIn             bool           `json:"signed_in"`
	Ready                bool           `json:"ready"`
	Status               string         `json:"status"`
	ErrorCode            string         `json:"error_code,omitempty"`
	DefaultEfforts       []string       `json:"default_efforts"`
	DefaultThinkingModes []string       `json:"default_thinking_modes"`
	Models               []HarnessModel `json:"models"`
}

// HarnessesReport combines Agent Ask readiness with each AI cleanup application's
// install, sign-in, and model/effort catalog status.
type HarnessesReport struct {
	AgentAskSatisfied  bool            `json:"agent_ask_satisfied"`
	AgentAskVersion    string          `json:"agent_ask_version,omitempty"`
	AgentAskMinVersion string          `json:"agent_ask_min_version,omitempty"`
	AgentAskErrorCode  string          `json:"agent_ask_error_code,omitempty"`
	AgentAskError      string          `json:"agent_ask_error,omitempty"`
	Harnesses          []HarnessStatus `json:"harnesses"`
}

type harnessSpec struct {
	id                   string
	name                 string
	defaultEfforts       []string
	defaultThinkingModes []string
	models               []HarnessModel
}

var cleanupHarnesses = []harnessSpec{
	{
		id:                   "codex",
		name:                 "Codex",
		defaultEfforts:       []string{"low", "medium", "high", "xhigh"},
		defaultThinkingModes: []string{"auto", "on", "off"},
		models: []HarnessModel{
			{ID: "gpt-5.4", Label: "GPT-5.4", Efforts: []string{"low", "medium", "high", "xhigh"}, ThinkingModes: []string{"auto", "on", "off"}},
			{ID: "gpt-5.3-codex", Label: "GPT-5.3 Codex", Efforts: []string{"low", "medium", "high", "xhigh"}, ThinkingModes: []string{"auto", "on", "off"}},
			{ID: "gpt-5.2-codex", Label: "GPT-5.2 Codex", Efforts: []string{"low", "medium", "high"}, ThinkingModes: []string{"auto", "on", "off"}},
			{ID: "o3", Label: "o3", Efforts: []string{"low", "medium", "high"}, ThinkingModes: []string{"auto", "on", "off"}},
		},
	},
	{
		id:                   "claude",
		name:                 "Claude Code",
		defaultEfforts:       []string{"low", "medium", "high"},
		defaultThinkingModes: []string{"auto", "on", "off"},
		models: []HarnessModel{
			{ID: "claude-sonnet-4-6", Label: "Claude Sonnet 4.6", Efforts: []string{"low", "medium", "high"}, ThinkingModes: []string{"auto", "on", "off"}},
			{ID: "claude-opus-4-6", Label: "Claude Opus 4.6", Efforts: []string{"low", "medium", "high", "max"}, ThinkingModes: []string{"auto", "on", "off"}},
			{ID: "claude-haiku-4-5", Label: "Claude Haiku 4.5", Efforts: []string{"low", "medium"}, ThinkingModes: []string{"auto", "off"}},
		},
	},
}

// InspectHarnesses performs a fresh read-only check of Agent Ask and the
// supported AI cleanup applications (Codex and Claude Code).
func (c Client) InspectHarnesses(ctx context.Context) (*HarnessesReport, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	req := requirementReport(ctx, c.toolManager(agentAskTool))
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	report := &HarnessesReport{
		AgentAskSatisfied:  req.Satisfied,
		AgentAskVersion:    req.DetectedVersion,
		AgentAskMinVersion: req.MinVersion,
		Harnesses:          make([]HarnessStatus, 0, len(cleanupHarnesses)),
	}
	if !req.Satisfied {
		err := requirementError(agentAskTool, req)
		report.AgentAskError = err.Error()
		report.AgentAskErrorCode = progress.ErrorCode(err)
	}
	probe := c.HarnessProbe
	if probe == nil {
		probe = probeHostHarness
	}
	for _, spec := range cleanupHarnesses {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		obs := probe(ctx, spec.id)
		status := HarnessStatus{
			ID:                   spec.id,
			Name:                 spec.name,
			Installed:            obs.Installed,
			Version:              obs.Version,
			SignedIn:             obs.SignedIn,
			Ready:                obs.Installed && obs.SignedIn,
			DefaultEfforts:       append([]string(nil), spec.defaultEfforts...),
			DefaultThinkingModes: append([]string(nil), spec.defaultThinkingModes...),
			Models:               cloneHarnessModels(spec.models),
		}
		switch {
		case !obs.Installed:
			status.Status = "not_installed"
			status.ErrorCode = "harness_not_installed"
		case !obs.SignedIn:
			status.Status = "not_signed_in"
			status.ErrorCode = "harness_not_signed_in"
		default:
			status.Status = "ready"
		}
		report.Harnesses = append(report.Harnesses, status)
	}
	return report, nil
}

func cloneHarnessModels(models []HarnessModel) []HarnessModel {
	out := make([]HarnessModel, len(models))
	for i, m := range models {
		out[i] = HarnessModel{
			ID:            m.ID,
			Label:         m.Label,
			Efforts:       append([]string(nil), m.Efforts...),
			ThinkingModes: append([]string(nil), m.ThinkingModes...),
		}
	}
	return out
}

func probeHostHarness(ctx context.Context, id string) HarnessObservation {
	bin, err := exec.LookPath(id)
	if err != nil {
		return HarnessObservation{}
	}
	version := probeHarnessVersion(ctx, bin)
	signedIn := probeHarnessSignedIn(id)
	return HarnessObservation{Installed: true, Version: version, SignedIn: signedIn}
}

func probeHarnessVersion(ctx context.Context, bin string) string {
	tctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	var out bytes.Buffer
	cmd := exec.CommandContext(tctx, bin, "--version")
	cmd.Stdout = &out
	if err := cmd.Run(); err != nil {
		return ""
	}
	line, _, _ := strings.Cut(strings.TrimSpace(out.String()), "\n")
	return strings.TrimSpace(line)
}

func probeHarnessSignedIn(id string) bool {
	home, _ := os.UserHomeDir()
	switch id {
	case "codex":
		if strings.TrimSpace(os.Getenv("OPENAI_API_KEY")) != "" {
			return true
		}
		codexHome := strings.TrimSpace(os.Getenv("CODEX_HOME"))
		if codexHome == "" && home != "" {
			codexHome = filepath.Join(home, ".codex")
		}
		if codexHome != "" {
			if fileNonEmpty(filepath.Join(codexHome, "auth.json")) {
				return true
			}
		}
		return false
	case "claude":
		if strings.TrimSpace(os.Getenv("ANTHROPIC_API_KEY")) != "" || strings.TrimSpace(os.Getenv("CLAUDE_CODE_OAUTH_TOKEN")) != "" {
			return true
		}
		claudeDir := strings.TrimSpace(os.Getenv("CLAUDE_CONFIG_DIR"))
		if claudeDir == "" && home != "" {
			claudeDir = filepath.Join(home, ".claude")
		}
		if claudeDir != "" {
			for _, name := range []string{".credentials.json", "credentials.json"} {
				if fileNonEmpty(filepath.Join(claudeDir, name)) {
					return true
				}
			}
		}
		if home != "" && fileNonEmpty(filepath.Join(home, ".claude.json")) {
			return true
		}
		return false
	default:
		return false
	}
}

func fileNonEmpty(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir() && info.Size() > 0
}
