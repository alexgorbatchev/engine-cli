package api

import (
	"context"
	"github.com/alexgorbatchev/engine-cli/internal/acquire"
)

type toolParams struct {
	Tool string `json:"tool"`
}
type toolsInspectParams struct {
	CheckUpdates bool `json:"check_updates"`
}
type dependencyParams struct {
	Tool         string   `json:"tool"`
	Dependencies []string `json:"dependencies"`
}
type sharedDependencyParams struct {
	Dependencies []string `json:"dependencies"`
}
type providerParams struct {
	Provider string `json:"provider"`
}

// toolClient runs and installs managed tools as the server is configured to.
func (s *Server) toolClient() acquire.Client {
	return acquire.Client{
		Runner:        s.config.ToolRunner,
		Installer:     s.config.ToolInstaller,
		LatestVersion: s.config.ToolLatestVersion,
		HarnessProbe:  s.config.HarnessProbe,
		FFmpegProbe:   s.config.FFmpegProbe,
	}
}

func (s *Server) toolOperations() []operation {
	client := s.toolClient()
	return []operation{
		defineEffect("tools.inspect", "read", nil, func(ctx context.Context, p toolsInspectParams) (any, error) {
			report, err := client.InspectTools(ctx)
			if err == nil && p.CheckUpdates {
				err = client.CheckToolUpdates(ctx, report)
			}
			return report, err
		}),
		defineEffect("tools.dependencies.install", "system", []string{"dependencies"}, func(ctx context.Context, p sharedDependencyParams) (any, error) {
			return client.ChangeDependencies(ctx, "install", p.Dependencies)
		}),
		defineEffect("tools.dependencies.update", "system", []string{"dependencies"}, func(ctx context.Context, p sharedDependencyParams) (any, error) {
			return client.ChangeDependencies(ctx, "update", p.Dependencies)
		}),
		defineEffect("tool.inspect", "read", []string{"tool"}, func(ctx context.Context, p toolParams) (any, error) { return client.InspectTool(ctx, p.Tool) }),
		defineEffect("tool.upgrade", "system", []string{"tool"}, func(ctx context.Context, p toolParams) (any, error) { return client.Upgrade(ctx, p.Tool) }),
		defineEffect("tool.dependencies.inspect", "read", []string{"tool"}, func(ctx context.Context, p dependencyParams) (any, error) {
			return client.Dependencies(ctx, p.Tool, "inspect", p.Dependencies)
		}),
		defineEffect("tool.dependencies.install", "system", []string{"tool"}, func(ctx context.Context, p dependencyParams) (any, error) {
			return client.Dependencies(ctx, p.Tool, "install", p.Dependencies)
		}),
		defineEffect("tool.dependencies.update", "system", []string{"tool"}, func(ctx context.Context, p dependencyParams) (any, error) {
			return client.Dependencies(ctx, p.Tool, "update", p.Dependencies)
		}),
		defineEffect("ai.list", "read", nil, func(ctx context.Context, _ emptyParams) (any, error) { return client.Providers(ctx) }),
		defineEffect("ai.inspect", "read", []string{"provider"}, func(ctx context.Context, p providerParams) (any, error) { return client.Provider(ctx, p.Provider) }),
		defineEffect("ai.harness.inspect", "read", nil, func(ctx context.Context, _ emptyParams) (any, error) { return s.toolClient().InspectHarnesses(ctx) }),
	}
}
