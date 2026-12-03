//go:build !unix

package keys

import "errors"

func mkfifo(string) error { return errors.New("no FIFO on this platform") }
