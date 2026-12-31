module github.com/elitea-ng/elitea-platform/libs/go/egresslib

go 1.26.0

require github.com/elitea-ng/elitea-platform/libs/go/objectids v0.0.0-00010101000000-000000000000

require (
	github.com/jackc/pgx/v5 v5.14.1 // indirect
	golang.org/x/sync v0.25.0 // indirect
)

replace github.com/elitea-ng/elitea-platform/libs/go/objectids => ../objectids
