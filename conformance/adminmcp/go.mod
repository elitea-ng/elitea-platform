module github.com/elitea-ng/elitea-platform/conformance/adminmcp

go 1.26.0

require github.com/elitea-ng/elitea-platform/conformance/nativeclient v0.0.0-00010101000000-000000000000

require (
	github.com/elitea-ng/elitea-platform/libs/go/objectids v0.0.0-00010101000000-000000000000 // indirect
	github.com/jackc/pgx/v5 v5.14.0 // indirect
	golang.org/x/net v0.65.0 // indirect
	golang.org/x/sync v0.25.0 // indirect
)

replace github.com/elitea-ng/elitea-platform/conformance/nativeclient => ../nativeclient

replace github.com/elitea-ng/elitea-platform/libs/go/objectids => ../../libs/go/objectids
