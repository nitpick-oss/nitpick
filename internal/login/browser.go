package login

import (
	"errors"
	"os"
	"os/exec"
	"runtime"
)

// OpenBrowser asks the desktop to open an address. It reports a failure and the caller
// carries on: the address is printed either way, and a machine with no desktop is the
// ordinary case on a server reached over ssh.
func OpenBrowser(address string) error {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		cmd = exec.Command("open", address)
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", address)
	default:
		if os.Getenv("DISPLAY") == "" && os.Getenv("WAYLAND_DISPLAY") == "" {
			return errors.New("no desktop session")
		}
		cmd = exec.Command("xdg-open", address)
	}
	return cmd.Start()
}
