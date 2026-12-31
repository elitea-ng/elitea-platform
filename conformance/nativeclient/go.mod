module github.com/elitea-ng/elitea-platform/conformance/nativeclient

go 1.26.0

require (
	github.com/beevik/etree v1.8.1
	github.com/russellhaering/goxmldsig v1.6.2
	golang.org/x/net v0.65.0
)

require (
	github.com/jackc/pgx/v5 v5.14.1 // indirect
	golang.org/x/sync v0.25.0 // indirect
)

require (
	github.com/elitea-ng/elitea-platform/libs/go/objectids v0.0.0-00010101000000-000000000000
	github.com/jonboulle/clockwork v0.5.0 // indirect
)

replace github.com/elitea-ng/elitea-platform/libs/go/objectids => ../../libs/go/objectids
