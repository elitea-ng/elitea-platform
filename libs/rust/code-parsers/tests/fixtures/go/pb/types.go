package pb

import "context"

type Item struct {
	ID string
}

type Adapter interface {
	Handle(ctx context.Context) error
}
