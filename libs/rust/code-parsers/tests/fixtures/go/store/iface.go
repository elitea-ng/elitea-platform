package store

import (
	"context"
	"example.com/pb"
)

type Filter struct {
	Limit int
}

type Store interface {
	Put(ctx context.Context, item *pb.Item) error
	List(filter Filter, adapters ...pb.Adapter) ([]*pb.Item, error)
}
