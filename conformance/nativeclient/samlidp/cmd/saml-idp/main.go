// Command saml-idp runs the samlidp identity provider as a service: the
// `saml-idp` service of the web E2E stack (deploy/docker-compose.e2e-standalone.yml).
//
//	saml-idp -addr 0.0.0.0:9410 -base-url http://saml.localhost:9410
//	saml-idp healthcheck -url http://127.0.0.1:9410/status
//
// It serves GET /sso (the redirect-binding AuthnRequest, answered with an
// auto-posting HTTP-POST binding form to the request's ACS URL), GET /metadata
// and GET /status, whose certificate_pem the stack registers as the SAML
// provider's signing certificate through the admin identity-provider API.
// The key is generated at start: a restart needs a new registration.
//
// `healthcheck` is for an image with no shell: it exits 0 when the URL
// answers 200.
package main

import (
	"context"
	"flag"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/elitea-ng/elitea-platform/conformance/nativeclient/samlidp"
)

func main() {
	if len(os.Args) > 1 && os.Args[1] == "healthcheck" {
		os.Exit(healthcheck(os.Args[2:]))
	}
	flags := flag.NewFlagSet("saml-idp", flag.ExitOnError)
	addr := flags.String("addr", "127.0.0.1:9410", "listen address")
	base := flags.String("base-url", "", "the origin the browser reaches the IdP at (default http://<addr>)")
	_ = flags.Parse(os.Args[1:])

	idp, err := samlidp.Listen(samlidp.Options{Addr: *addr, BaseURL: *base})
	if err != nil {
		fmt.Fprintln(os.Stderr, "saml-idp:", err)
		os.Exit(1)
	}
	fmt.Printf("saml-idp: listening on %s, entity id %s\n", idp.Addr(), idp.EntityID)
	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGINT, syscall.SIGTERM)
	<-stop
	_ = idp.Close()
}

func healthcheck(args []string) int {
	flags := flag.NewFlagSet("healthcheck", flag.ExitOnError)
	target := flags.String("url", "http://127.0.0.1:9410/status", "the URL to probe")
	_ = flags.Parse(args)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, *target, nil)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	_ = response.Body.Close()
	if response.StatusCode != http.StatusOK {
		fmt.Fprintln(os.Stderr, "HTTP", response.StatusCode)
		return 1
	}
	return 0
}
