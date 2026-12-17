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

// SetProviderMaxWait shortens the provider call's deadline for a test and
// restores it.
func SetProviderMaxWait(wait time.Duration) (restore func()) {
	previous := providerMaxWait
	providerMaxWait = wait
	return func() { providerMaxWait = previous }
}
