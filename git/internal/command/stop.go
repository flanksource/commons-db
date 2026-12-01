// Stopping a git whose context ends: asked to stop first, so it removes the lock files it holds,
// and killed only if it hasn't stopped within StopGrace.
package command

import (
	"os/exec"
	"syscall"
	"time"
)

// StopGrace is how long a git asked to stop has to remove its lock files and exit before it is
// killed.
const StopGrace = 10 * time.Second

// StopOnCancel makes cmd, made with exec.CommandContext, ask git to stop when its context ends
// rather than kill it: a killed git leaves its lock files behind, and every later git that
// needs them fails until they are removed. Git still running StopGrace after it was asked is
// killed.
func StopOnCancel(cmd *exec.Cmd) {
	cmd.Cancel = func() error {
		// A platform without signals (Windows) can only kill.
		if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
			return cmd.Process.Kill()
		}
		return nil
	}
	cmd.WaitDelay = StopGrace
}
