package runtimecomposition

import (
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/egresstoken"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/workspaceruntime"
)

// The worker egress route reuses the workspace proxy URL and minter. Off
// builds nothing; on without both refuses the start.
func TestNewWorkerEgressProxy(t *testing.T) {
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	minter, err := egresstoken.New(key)
	if err != nil {
		t.Fatal(err)
	}
	if proxy, err := newWorkerEgressProxy(WorkspaceDependencies{}); proxy != nil || err != nil {
		t.Fatalf("off: %v %v", proxy, err)
	}
	for name, egress := range map[string]workspaceruntime.Egress{
		"no url":           {Minter: minter},
		"no minter":        {ProxyURL: "http://p:3128"},
		"typed nil minter": {ProxyURL: "http://p:3128", Minter: (*egresstoken.Minter)(nil)},
	} {
		if _, err := newWorkerEgressProxy(WorkspaceDependencies{Egress: egress, WorkerEgressProxy: true}); !errors.Is(err, errWorkerEgressProxyIncomplete) {
			t.Fatalf("%s: err = %v", name, err)
		}
	}
	proxy, err := newWorkerEgressProxy(WorkspaceDependencies{
		Egress:            workspaceruntime.Egress{ProxyURL: "http://elitea-egress-proxy:3128/", Minter: minter},
		WorkerEgressProxy: true,
	})
	if err != nil || proxy.ProxyURL != "http://elitea-egress-proxy:3128" || proxy.Validate() != nil {
		t.Fatalf("proxy = %+v, %v", proxy, err)
	}
}
