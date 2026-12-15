package cli

import (
	"github.com/glassops-platform/glassops/internal/ci"
	"github.com/glassops-platform/glassops/internal/core/permit"
)

// currentRun is the GitHub Actions run a command runs in, or nil on any other CI, off CI, or
// when GitHub reports no run Id or repository. gate --ops records it in an operations PERMIT,
// and an op step refuses the PERMIT in another run. The run attempt is left out on purpose, so
// re-running a failed job of the same run still uses the PERMIT.
func currentRun(c ci.CI) *permit.Run {
	if c == nil || c.Name() != "github" {
		return nil
	}
	x := c.Context()
	if x.RunID == "" || x.Repo == "" {
		return nil
	}
	return &permit.Run{CI: "github", Repository: x.Repo, ID: x.RunID}
}
