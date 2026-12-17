package internaltoolgrpc

import "time"

// SetKeepaliveInterval shortens the keepalive for a test and restores it.
func SetKeepaliveInterval(interval time.Duration) (restore func()) {
	previous := keepaliveInterval
	keepaliveInterval = interval
	return func() { keepaliveInterval = previous }
}

// SetProviderPollInterval shortens the provider poll for a test and restores it.
func SetProviderPollInterval(interval time.Duration) (restore func()) {
	previous := providerPollInterval
	providerPollInterval = interval
	return func() { providerPollInterval = previous }
}
