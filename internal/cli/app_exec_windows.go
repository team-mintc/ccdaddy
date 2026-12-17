package cli

import "errors"

// execReplace is never planned on Windows, where the window runs in process.
func execReplace([]string) error {
	return errors.New("replacing the process is not supported on Windows")
}
