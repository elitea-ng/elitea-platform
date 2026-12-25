module github.com/elitea-ng/elitea-platform/libs/go/securitysignalclient

go 1.26.0

replace github.com/elitea-ng/elitea-platform/libs/proto/gen/go => ../../proto/gen/go

require (
	github.com/elitea-ng/elitea-platform/libs/proto/gen/go v0.0.0
	go.opentelemetry.io/otel v1.48.0
	go.opentelemetry.io/otel/metric v1.48.0
	go.opentelemetry.io/otel/sdk/metric v1.48.0
	google.golang.org/grpc v1.86.0
)

require github.com/jackc/pgx/v5 v5.13.0 // indirect

require (
	github.com/cespare/xxhash/v2 v2.3.0 // indirect
	github.com/elitea-ng/elitea-platform/libs/go/objectids v0.0.0-00010101000000-000000000000
	github.com/go-logr/logr v1.4.4 // indirect
	github.com/go-logr/stdr v1.2.2 // indirect
	github.com/google/uuid v1.6.0 // indirect
	go.opentelemetry.io/auto/sdk v1.2.2 // indirect
	go.opentelemetry.io/otel/log v1.48.0 // indirect
	go.opentelemetry.io/otel/sdk v1.48.0 // indirect
	go.opentelemetry.io/otel/trace v1.48.0 // indirect
	golang.org/x/net v0.65.0 // indirect
	golang.org/x/sys v0.51.0 // indirect
	golang.org/x/text v0.45.0 // indirect
	google.golang.org/genproto/googleapis/rpc v0.0.0-20260921155816-b14227669459 // indirect
	google.golang.org/protobuf v1.36.12 // indirect
)

replace github.com/elitea-ng/elitea-platform/libs/go/objectids => ../objectids
