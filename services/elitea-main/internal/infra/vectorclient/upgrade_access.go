package vectorclient

import (
	vectorv1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/vector/v1"
)

// Vectors is the raw vector service client. Only the upgrade tool uses it: its
// vector step lists, moves and drops the points that still sit under numbers
// (internal/infra/vectorguids). The server's own calls go through the typed
// methods of Client.
func (c *Client) Vectors() vectorv1.VectorServiceClient { return c.vectors }
