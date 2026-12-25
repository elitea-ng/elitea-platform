package main

import (
	"context"
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/libs/go/vaultkey"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/runtimecomposition"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/transport/runtimegrpc"
)

const providerCredentialTestKey = "ZmDfcTF7_60GrrY167zsiPd67pEvs0aGOv2oasOM1Pg="

func providerCredentialTestRing(t *testing.T) *vaultkey.Ring {
	t.Helper()
	ring, err := vaultkey.New(vaultkey.LegacyKeyID, map[string][]byte{vaultkey.LegacyKeyID: []byte(providerCredentialTestKey)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(ring.Destroy)
	return ring
}

// neverDialledPool is a pool that never connects: pgxpool dials on first use.
func neverDialledPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	pool, err := pgxpool.New(context.Background(), "postgres://nobody@127.0.0.1:1/none?connect_timeout=1")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return pool
}

// The provider credential service (issue #2973) registers only when its list
// names someone, admits exactly that list, and refuses at boot a list it
// could not serve.
func TestProviderCredentialServiceRegistration(t *testing.T) {
	base := []runtimegrpc.PlatformService{{Name: "base"}}
	ring := providerCredentialTestRing(t)
	pool := neverDialledPool(t)

	services, release, err := withProviderCredentials(base, " , ", pool, ring, objectids.ProjectIDFromTestNumber(1), nil)
	release()
	if err != nil || len(services) != 1 {
		t.Fatalf("an empty list: %v %v", services, err)
	}
	for name, call := range map[string]func() error{
		"no database": func() error {
			_, _, err := withProviderCredentials(base, "dns:elitea-llm-gateway", nil, ring, objectids.ProjectIDFromTestNumber(1), nil)
			return err
		},
		"not an identity": func() error {
			_, _, err := withProviderCredentials(base, "elitea-llm-gateway", pool, ring, objectids.ProjectIDFromTestNumber(1), nil)
			return err
		},
	} {
		if err := call(); err == nil || !strings.Contains(err.Error(), ProviderCredentialServiceClientsEnv) {
			t.Errorf("%s: err=%v", name, err)
		}
	}
	// The development opt-out has no key ring: no grant key, so nothing is
	// served, and the boot goes on.
	if services, _, err := withProviderCredentials(base, "dns:elitea-llm-gateway", pool, nil, objectids.ProjectIDFromTestNumber(1), nil); err != nil || len(services) != 1 {
		t.Errorf("no vault key ring: %v %v", services, err)
	}
	if _, _, err := withProviderCredentials(base, "dns:elitea-llm-gateway", pool, ring, objectids.ProjectID{}, nil); err == nil {
		t.Error("no public project: accepted")
	}

	services, release, err = withProviderCredentials(base, "dns:elitea-llm-gateway", pool, ring, objectids.ProjectIDFromTestNumber(1), nil)
	if err != nil || len(services) != 2 {
		t.Fatalf("a named gateway: %v %v", services, err)
	}
	defer release()
	added := services[1]
	if added.Name != "elitea.gateway.v1.ProviderCredentialService" || added.Register == nil ||
		!added.Clients.Allows("dns:elitea-llm-gateway") || added.Clients.Allows("dns:elitea-worker") {
		t.Fatalf("registered %+v", added)
	}
	if got := platformClientsFromEnv(func(name string) string {
		if name == ProviderCredentialServiceClientsEnv {
			return "dns:x"
		}
		return ""
	}).ProviderCredential; got != "dns:x" {
		t.Fatalf("read %q from %s", got, ProviderCredentialServiceClientsEnv)
	}
}

// With the runtime off, the chart opens the platform listener for the
// gateway alone: no ModelService clients, a provider credential list. Boot
// accepts that, and still refuses an empty ModelService list in every other
// case.
func TestPlatformListenerForTheGatewayAlone(t *testing.T) {
	clients := platformClients{ProviderCredential: "dns:elitea-llm-gateway"}
	services, err := platformServices(http.NotFoundHandler(), clients, nil)
	if err != nil || len(services) != 0 {
		t.Fatalf("gateway-only listener: %v %v", services, err)
	}
	for name, other := range map[string]platformClients{
		"no list":                {},
		"artifact without model": {Artifact: "dns:elitea-worker", ProviderCredential: "dns:elitea-llm-gateway"},
		"tool without model":     {InternalTool: "dns:elitea-worker", ProviderCredential: "dns:elitea-llm-gateway"},
	} {
		if _, err := platformServices(http.NotFoundHandler(), other, nil); err == nil ||
			!strings.Contains(err.Error(), ModelServiceClientsEnv) {
			t.Errorf("%s: err=%v", name, err)
		}
	}
	// A listener that would serve nothing (no vault key ring, so no
	// provider credential service) is not opened.
	server, err := newPlatformServer(runtimecomposition.Config{PlatformAddress: "127.0.0.1:0"}, func() ([]runtimegrpc.PlatformService, error) {
		return nil, nil
	})
	if err != nil || server != nil {
		t.Errorf("a platform listener with no service: %v, %v", server, err)
	}
}

// With the runtime off, the gateway-only listener needs its material like
// any other (#3502): the gateway resolves every provider credential there, so
// absent files fail the boot instead of a closed listener the gateway cannot
// reach. Partial files fail it as well, and so do absent files with the
// runtime on.
func TestTheGatewayOnlyListenerRequiresItsMaterial(t *testing.T) {
	dir := t.TempDir()
	absent := runtimegrpc.ServerTLSFiles{
		CertificateChainPath: dir + "/content-server.crt", PrivateKeyPath: dir + "/content-server.key", ClientCAPath: dir + "/runtime-ca.crt",
	}
	services := func() ([]runtimegrpc.PlatformService, error) {
		return []runtimegrpc.PlatformService{{Name: "x"}}, nil
	}
	if server, err := newPlatformServer(runtimecomposition.Config{PlatformAddress: "127.0.0.1:0", PlatformTLS: absent}, services); err == nil {
		t.Fatalf("runtime off, no material: the boot went on (server %v)", server)
	}
	if _, err := newPlatformServer(runtimecomposition.Config{Enabled: true, PlatformAddress: "127.0.0.1:0", PlatformTLS: absent}, services); err == nil {
		t.Fatal("runtime on, no material: the boot went on")
	}
	// One file present and the others not is an error with the runtime off too.
	if err := os.WriteFile(absent.ClientCAPath, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := newPlatformServer(runtimecomposition.Config{PlatformAddress: "127.0.0.1:0", PlatformTLS: absent}, services); err == nil {
		t.Fatal("runtime off, partial material: the boot went on")
	}
}
