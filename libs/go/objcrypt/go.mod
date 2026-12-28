module github.com/elitea-ng/elitea-platform/libs/go/objcrypt

go 1.26.0

require (
	github.com/elitea-ng/elitea-platform/libs/go/objectids v0.0.0-00010101000000-000000000000
	github.com/tink-crypto/tink-go/v2 v2.9.0
)

require (
	github.com/jackc/pgx/v5 v5.14.0 // indirect
	golang.org/x/crypto v0.62.0 // indirect
	golang.org/x/sync v0.25.0 // indirect
	golang.org/x/sys v0.51.0 // indirect
	google.golang.org/protobuf v1.36.12 // indirect
)

replace github.com/elitea-ng/elitea-platform/libs/go/objectids => ../objectids
