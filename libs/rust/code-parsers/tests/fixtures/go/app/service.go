package app

import (
	"context"
	"io"
	f "os"
	"time"

	"example.com/pb"
	"example.com/store"
)

type Base struct{}

func (b *Base) Run() {}

type Server struct {
	*Base
	io.Reader
	Host, Alt string `json:"h"`
	Items     map[string][]*pb.Item
	Store     store.Store
}

func (s *Server) Process(ctx context.Context, ds ...pb.Adapter) ([]*pb.Item, error) {
	_ = time.Now().UTC()
	_ = ds[0].Handle(ctx)
	_ = f.Getenv("K")
	s.Run()
	return s.Store.List(store.Filter{Limit: 10}, ds...)
}
