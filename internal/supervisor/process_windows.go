//go:build windows

package supervisor

import "os/exec"

// processAlive is a no-op on Windows: liveness is determined by pinging the
// HTTP endpoint instead (os.FindProcess succeeds for arbitrary pids there).
func processAlive(_ int) bool { return false }

// prepareCmd needs no special attributes on Windows.
func prepareCmd(_ *exec.Cmd) {}

// terminateProcess kills the child process on Windows.
func terminateProcess(cmd *exec.Cmd) error {
	if cmd.Process == nil {
		return nil
	}
	return cmd.Process.Kill()
}
