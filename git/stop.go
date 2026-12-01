// Stopping a git a caller runs itself as this package stops its own: asked to stop when its
// context ends, so it removes its lock files, and killed only after StopGrace.
package git

import (
	"os/exec"

	gitcommand "github.com/flanksource/commons-db/git/internal/command"
)

// StopGrace is how long a git asked to stop has to remove its lock files and exit before it is
// killed.
const StopGrace = gitcommand.StopGrace

// StopOnCancel makes cmd, made with exec.CommandContext, ask git to stop when its context ends
// rather than kill it, as every git this package runs is stopped: a killed git leaves its lock
// files behind, and every later git that needs them fails until they are removed. Git still
// running StopGrace after it was asked is killed.
func StopOnCancel(cmd *exec.Cmd) {
	gitcommand.StopOnCancel(cmd)
}
