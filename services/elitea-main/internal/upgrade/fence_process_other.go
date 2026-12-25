//go:build !unix

package upgrade

import "errors"

var errNoProcessFence = errors.New("the native fence needs a Unix system")

func groupAlive(int) bool                 { return false }
func signalGroup(int, bool) error         { return errNoProcessFence }
func spawnDetached(specFile) (int, error) { return 0, errNoProcessFence }
