package guidnames

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/storage"
)

func TestEveryIssuerOfAnUploadAddressUsesOneLifetime(t *testing.T) {
	require.Equal(t, 15*time.Minute, storage.UploadGrantTTL)
}

func TestTheEstimateOfTheTimeThatIsLeft(t *testing.T) {
	require.Equal(t, 30*time.Second, remaining(100, 400, 10*time.Second), "300 more at 10 per second")
	require.Zero(t, remaining(0, 400, time.Second), "nothing done: no speed to estimate with")
	require.Zero(t, remaining(500, 400, time.Second), "more than expected: no estimate")
	require.Zero(t, remaining(100, 0, time.Second), "nothing is known of the total")
}
