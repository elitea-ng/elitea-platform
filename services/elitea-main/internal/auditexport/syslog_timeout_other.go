//go:build !linux

package auditexport

import (
	"net"
	"time"
)

// setUserTimeout is the fallback where TCP_USER_TIMEOUT does not exist:
// the sink's write deadline of the same length bounds every write
// (SyslogSink.writeFrame), so a write to a peer that stopped reading fails
// within it.
func setUserTimeout(net.Conn, time.Duration) error { return nil }
