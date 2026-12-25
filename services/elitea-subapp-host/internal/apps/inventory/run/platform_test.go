package run_test

// The Inventory platform service (issue #1244): graph deletion over gRPC with
// mutual TLS (elitea.subapp.v1.PlatformOperations), authorised by the
// verified client certificate and nothing else. The server, the TLS and the
// invocation manager are real; the engine is a table of tools that records
// what it was asked.

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	subappv1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/subapp/v1"
	"github.com/elitea-ng/elitea-platform/services/elitea-subapp-host/internal/apps/inventory"
	"github.com/elitea-ng/elitea-platform/services/elitea-subapp-host/internal/apps/inventory/run"
	"github.com/elitea-ng/elitea-platform/services/elitea-subapp-host/internal/spi"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/status"
)

type pki struct {
	ca     *x509.Certificate
	caKey  *ecdsa.PrivateKey
	pool   *x509.CertPool
	serial int64
}

func newPKI(t *testing.T) *pki {
	t.Helper()
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	template := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "ca"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), IsCA: true,
		KeyUsage: x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature, BasicConstraintsValid: true}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	ca, _ := x509.ParseCertificate(der)
	pool := x509.NewCertPool()
	pool.AddCert(ca)
	return &pki{ca: ca, caKey: key, pool: pool, serial: 1}
}

func (p *pki) leaf(t *testing.T, cn string, usage x509.ExtKeyUsage) tls.Certificate {
	t.Helper()
	p.serial++
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	template := &x509.Certificate{SerialNumber: big.NewInt(p.serial), Subject: pkix.Name{CommonName: cn},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{usage},
		IPAddresses: []net.IP{net.ParseIP("127.0.0.1")}}
	der, err := x509.CreateCertificate(rand.Reader, template, p.ca, &key.PublicKey, p.caKey)
	if err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}
}

// engineLog records the platform tools the fake engine was asked to run.
type engineLog struct {
	mu    sync.Mutex
	calls []map[string]any
	// answer is the engine's reply to a delete tool.
	answer func(tool string, arguments map[string]any) (map[string]any, error)
}

func (e *engineLog) tool(name string) run.Tool {
	return func(_ context.Context, arguments map[string]any, _ *spi.Context) (map[string]any, error) {
		e.mu.Lock()
		e.calls = append(e.calls, arguments)
		e.mu.Unlock()
		if e.answer != nil {
			return e.answer(name, arguments)
		}
		return nil, fmt.Errorf("no answer for %s", name)
	}
}

func (e *engineLog) count() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return len(e.calls)
}

func engineDocument(value map[string]any) map[string]any {
	text, _ := json.Marshal(value)
	return map[string]any{"success": true, "result": string(text)}
}

// platformRig is an Inventory runner over a fake engine and a real manager,
// served on a loopback mTLS gRPC listener for the clients on the allowlist.
type platformRig struct {
	runner  *run.Runner
	manager *spi.Manager
	engine  *engineLog
	pki     *pki
	addr    string
}

func newPlatformRig(t *testing.T, clients []string) *platformRig {
	t.Helper()
	engine := &engineLog{answer: func(tool string, arguments map[string]any) (map[string]any, error) {
		if tool == "delete_graph" {
			return engineDocument(map[string]any{"deleted": true, "project_id": "00000000-0000-0000-0000-000000000007", "application_id": "00000000-0000-0000-0000-000000000070",
				"entities": 5, "relations": 4, "sources": 2, "documents": 3}), nil
		}
		return engineDocument(map[string]any{"project_id": "00000000-0000-0000-0000-000000000007", "toolkits": []string{"00000000-0000-0000-0000-000000000070", "00000000-0000-0000-0000-000000000071"},
			"entities": 9, "relations": 8, "sources": 4, "documents": 6}), nil
	}}
	p := newPKI(t)
	runner := &run.Runner{
		RunnerName: "sidecar", RequireVerifiedProject: true,
		DeleteGraph:         engine.tool("delete_graph"),
		DeleteProjectGraphs: engine.tool("delete_project_graphs"),
		Tools: map[string]run.Tool{"run_ingestion": func(ctx context.Context, _ map[string]any, tc *spi.Context) (map[string]any, error) {
			return nil, fmt.Errorf("replaced per test")
		}},
		StopWait: 2 * time.Second,
	}
	manager := spi.NewManager(nil, time.Hour, nil)
	manager.Start(t.Context())
	t.Cleanup(manager.Stop)
	runner.AttachManager(manager)

	serverCert := p.leaf(t, "host", x509.ExtKeyUsageServerAuth)
	tlsConfig := &tls.Config{Certificates: []tls.Certificate{serverCert}, ClientCAs: p.pool,
		ClientAuth: tls.RequireAndVerifyClientCert, MinVersion: tls.VersionTLS12}
	server, err := spi.NewPlatformGRPCServer(runner, clients, tlsConfig, nil)
	if err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(server.Stop)
	return &platformRig{runner: runner, manager: manager, engine: engine, pki: p, addr: listener.Addr().String()}
}

func (r *platformRig) client(t *testing.T, cn string) subappv1.PlatformOperationsClient {
	t.Helper()
	cfg := &tls.Config{RootCAs: r.pki.pool, MinVersion: tls.VersionTLS12}
	if cn != "" {
		cfg.Certificates = []tls.Certificate{r.pki.leaf(t, cn, x509.ExtKeyUsageClientAuth)}
	}
	conn, err := grpc.NewClient(r.addr, grpc.WithTransportCredentials(credentials.NewTLS(cfg)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return subappv1.NewPlatformOperationsClient(conn)
}

func callCtx() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), 15*time.Second)
}

func (r *platformRig) deleteToolkit(c subappv1.PlatformOperationsClient, project, toolkit string) (*subappv1.DeleteToolkitResponse, error) {
	ctx, cancel := callCtx()
	defer cancel()
	return c.DeleteToolkit(ctx, &subappv1.DeleteToolkitRequest{ProjectId: project, ToolkitId: toolkit})
}

func (r *platformRig) deleteProject(c subappv1.PlatformOperationsClient, project string) (*subappv1.DeleteProjectResponse, error) {
	ctx, cancel := callCtx()
	defer cancel()
	return c.DeleteProject(ctx, &subappv1.DeleteProjectRequest{ProjectId: project})
}

// startIngest runs run_ingestion for (project, toolkit) through the manager
// until it is stopped; obeys decides whether it honours the stop.
func (r *platformRig) startIngest(t *testing.T, project string, toolkit any, obeys bool) *spi.Invocation {
	t.Helper()
	started := make(chan struct{})
	r.runner.Tools["run_ingestion"] = func(ctx context.Context, _ map[string]any, tc *spi.Context) (map[string]any, error) {
		close(started)
		if !obeys {
			// An ingest that ignores the stop, for longer than any wait here.
			time.Sleep(4 * time.Second)
			return map[string]any{"success": true, "result": "late"}, nil
		}
		for {
			if err := tc.Checkpoint(); err != nil {
				return nil, err
			}
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(5 * time.Millisecond):
			}
		}
	}
	family, _ := inventory.Toolkits.Resolve("inventory")
	request := map[string]any{"configuration": map[string]any{"application_id": toolkit},
		"parameters": map[string]any{"source": map[string]any{"toolkit": "git"}}}
	call := spi.Invoke{Family: family, Toolkit: "inventory", Tool: "run_ingestion",
		Request: request, Identity: spi.Identity{ProjectID: project}}
	// As spi.Server.invoke does: the labels go on at registration.
	invocation, err := r.manager.SubmitLabelled(t.Context(), "inventory", "run_ingestion", r.runner.Labels(call), func(ctx context.Context, tc *spi.Context) (map[string]any, error) {
		return r.runner.Invoke(ctx, call, tc)
	})
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("the ingest never started")
	}
	return invocation
}

// An ingest REGISTERED while a deletion is under way — accepted by the
// manager, but its run not yet begun (it has not reached Invoke, let alone
// any label it could set from inside) — is found and stopped all the same,
// because its project and toolkit labels went on at registration
// (Runner.Labels, spi.Manager.SubmitLabelled). Before, StopMatching read an
// unlabelled invocation and the ingest ran on to write the graph back.
func TestAnIngestRegisteredMidDeleteIsStopped(t *testing.T) {
	rig := newPlatformRig(t, []string{"elitea-main"})
	family, _ := inventory.Toolkits.Resolve("inventory")
	request := map[string]any{"configuration": map[string]any{"application_id": "00000000-0000-0000-0000-000000000070"},
		"parameters": map[string]any{"source": map[string]any{"toolkit": "git"}}}
	call := spi.Invoke{Family: family, Toolkit: "inventory", Tool: "run_ingestion",
		Request: request, Identity: spi.Identity{ProjectID: "00000000-0000-0000-0000-000000000007"}}
	labels := rig.runner.Labels(call)
	if labels["project"] != "00000000-0000-0000-0000-000000000007" || labels["toolkit"] != "00000000-0000-0000-0000-000000000070" {
		t.Fatalf("labels from the call: %v", labels)
	}
	if rig.runner.Labels(spi.Invoke{Family: family, Tool: "search_graph", Request: request}) != nil {
		t.Fatal("a read tool carries labels")
	}

	// The run never reaches Invoke until the deletion has had its say: it
	// is registered, in flight, and sitting before its first line — where a
	// real run's first Checkpoint (Invoke's) would see the stop, as this
	// one does.
	release := make(chan struct{})
	ran := make(chan error, 1)
	invocation, err := rig.manager.SubmitLabelled(t.Context(), "inventory", "run_ingestion", labels, func(ctx context.Context, tc *spi.Context) (map[string]any, error) {
		for {
			if err := tc.Checkpoint(); err != nil {
				ran <- err
				return nil, err
			}
			select {
			case <-release:
				ran <- nil
				return rig.runner.Invoke(ctx, call, tc)
			case <-ctx.Done():
				ran <- ctx.Err()
				return nil, ctx.Err()
			case <-time.After(5 * time.Millisecond):
			}
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rig.deleteToolkit(rig.client(t, "elitea-main"), "00000000-0000-0000-0000-000000000007", "00000000-0000-0000-0000-000000000070"); err != nil {
		t.Fatalf("the deletion did not go through: %v", err)
	}
	select {
	case err := <-ran:
		if err == nil {
			t.Fatal("the registered ingest ran instead of being stopped")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the registered ingest was neither stopped nor run")
	}
	body, _ := rig.manager.Poll(t.Context(), "inventory", "run_ingestion", invocation.ID)
	if body["status"] != "Error" {
		t.Fatalf("the registered ingest did not end as stopped: %v", body)
	}
	if rig.manager.InFlight() != 0 || rig.engine.count() != 1 {
		t.Fatalf("in flight %d, engine calls %d", rig.manager.InFlight(), rig.engine.count())
	}
	close(release)
}

func TestGraphDeletionIsGRPCAuthorisedByTheMainCertificate(t *testing.T) {
	rig := newPlatformRig(t, []string{"elitea-main"})
	main := rig.client(t, "elitea-main")

	toolkit, err := rig.deleteToolkit(main, "00000000-0000-0000-0000-000000000007", "00000000-0000-0000-0000-000000000070")
	if err != nil {
		t.Fatal(err)
	}
	if !toolkit.GetDeleted() || toolkit.GetRemoved().GetEntities() != 5 || toolkit.GetRemoved().GetDocuments() != 3 ||
		toolkit.GetProjectId() != "00000000-0000-0000-0000-000000000007" || toolkit.GetToolkitId() != "00000000-0000-0000-0000-000000000070" {
		t.Fatalf("%v", toolkit)
	}
	call := rig.engine.calls[0]
	if call["project_id"] != "00000000-0000-0000-0000-000000000007" || call["application_id"] != "00000000-0000-0000-0000-000000000070" || call["family"] != "platform" || call["tool"] != "delete_graph" {
		t.Fatalf("the engine was asked %v", call)
	}
	if params, _ := call["params"].(map[string]any); params["output_format"] != "json" {
		t.Fatalf("params = %v", call["params"])
	}

	project, err := rig.deleteProject(main, "00000000-0000-0000-0000-000000000007")
	if err != nil {
		t.Fatal(err)
	}
	if len(project.GetGraphToolkitIds()) != 2 || project.GetGraphToolkitIds()[1] != "00000000-0000-0000-0000-000000000071" ||
		project.GetGraphs().GetEntities() != 9 || project.GetGraphs().GetRelations() != 8 {
		t.Fatalf("%v", project)
	}
	if last := rig.engine.calls[1]; last["tool"] != "delete_project_graphs" || last["project_id"] != "00000000-0000-0000-0000-000000000007" || last["application_id"] != nil {
		t.Fatalf("the engine was asked %v", last)
	}

	// A toolkit with no graph is an empty success.
	rig.engine.answer = func(string, map[string]any) (map[string]any, error) {
		return engineDocument(map[string]any{"deleted": false, "project_id": "00000000-0000-0000-0000-000000000007", "application_id": "00000000-0000-0000-0000-000000000099",
			"entities": 0, "relations": 0, "sources": 0, "documents": 0}), nil
	}
	none, err := rig.deleteToolkit(main, "00000000-0000-0000-0000-000000000007", "00000000-0000-0000-0000-000000000099")
	if err != nil || none.GetDeleted() {
		t.Fatalf("%v %v", none, err)
	}
}

func TestOnlyTheAllowedCertificateMayDeleteGraphs(t *testing.T) {
	rig := newPlatformRig(t, []string{"elitea-main"})

	other := rig.client(t, "somebody-else")
	if _, err := rig.deleteToolkit(other, "00000000-0000-0000-0000-000000000007", "00000000-0000-0000-0000-000000000070"); status.Code(err) != codes.PermissionDenied {
		t.Fatalf("a verified certificate off the allowlist: %v", err)
	}
	if _, err := rig.deleteProject(other, "00000000-0000-0000-0000-000000000007"); status.Code(err) != codes.PermissionDenied {
		t.Fatalf("a verified certificate off the allowlist: %v", err)
	}
	if _, err := rig.deleteToolkit(rig.client(t, ""), "00000000-0000-0000-0000-000000000007", "00000000-0000-0000-0000-000000000070"); err == nil {
		t.Fatal("a client with no certificate was served")
	}
	if n := rig.engine.count(); n != 0 {
		t.Fatalf("the engine was called %d time(s) for refused callers", n)
	}
}

func TestThePlatformServiceBuildsOnlyWithClientsAndMutualTLS(t *testing.T) {
	p := newPKI(t)
	cert := p.leaf(t, "host", x509.ExtKeyUsageServerAuth)
	mtls := &tls.Config{Certificates: []tls.Certificate{cert}, ClientCAs: p.pool, ClientAuth: tls.RequireAndVerifyClientCert}
	runner := &run.Runner{}
	if _, err := spi.NewPlatformGRPCServer(runner, nil, mtls, nil); err == nil {
		t.Fatal("a service was built with no allowed clients")
	}
	for name, cfg := range map[string]*tls.Config{
		"nil":          nil,
		"no client CA": {Certificates: []tls.Certificate{cert}},
		"not required": {Certificates: []tls.Certificate{cert}, ClientCAs: p.pool, ClientAuth: tls.VerifyClientCertIfGiven},
	} {
		if _, err := spi.NewPlatformGRPCServer(runner, []string{"elitea-main"}, cfg, nil); err == nil {
			t.Errorf("%s: a service was built without mutual TLS", name)
		}
	}
}

func TestIdsInTheRequestAreValidated(t *testing.T) {
	rig := newPlatformRig(t, []string{"elitea-main"})
	main := rig.client(t, "elitea-main")
	for _, ids := range [][2]string{{"", "00000000-0000-0000-0000-000000000070"}, {"0", "00000000-0000-0000-0000-000000000070"}, {"00000000-0000-0000-0000-000000000007", ""}, {"00000000-0000-0000-0000-000000000007", "-3"}, {"00000000-0000-0000-0000-000000000000", "00000000-0000-0000-0000-000000000070"}, {"00000000-0000-0000-0000-000000000007", "00000000-0000-0000-0000-000000000000"}} {
		if _, err := rig.deleteToolkit(main, ids[0], ids[1]); status.Code(err) != codes.InvalidArgument {
			t.Errorf("toolkit %v: %v", ids, err)
		}
	}
	for _, project := range []string{"", "0", "-4", "not a guid", "00000000-0000-0000-0000-000000000000", "0193A1B2-C3D4-7E5F-8A9B-0C1D2E3F4A5B"} {
		if _, err := rig.deleteProject(main, project); status.Code(err) != codes.InvalidArgument {
			t.Errorf("project %q: %v", project, err)
		}
	}
	if n := rig.engine.count(); n != 0 {
		t.Fatalf("the engine was called %d time(s) for invalid requests", n)
	}
}

func TestDeletingAToolkitStopsItsRunningIngestsFirst(t *testing.T) {
	rig := newPlatformRig(t, []string{"elitea-main"})
	mine := rig.startIngest(t, "00000000-0000-0000-0000-000000000007", "00000000-0000-0000-0000-000000000070", true)
	// The same project's other toolkit, and another project's same toolkit id.
	sibling := rig.startIngest(t, "00000000-0000-0000-0000-000000000007", "00000000-0000-0000-0000-000000000071", true)
	foreign := rig.startIngest(t, "00000000-0000-0000-0000-000000000008", "00000000-0000-0000-0000-000000000070", true)

	if _, err := rig.deleteToolkit(rig.client(t, "elitea-main"), "00000000-0000-0000-0000-000000000007", "00000000-0000-0000-0000-000000000070"); err != nil {
		t.Fatal(err)
	}
	body, _ := rig.manager.Poll(t.Context(), "inventory", "run_ingestion", mine.ID)
	if body["status"] != "Error" || !strings.Contains(fmt.Sprint(body["result"]), "cancelled") {
		t.Fatalf("the toolkit's ingest was not cancelled: %v", body)
	}
	for name, other := range map[string]*spi.Invocation{"sibling toolkit": sibling, "another project": foreign} {
		if body, _ := rig.manager.Poll(t.Context(), "inventory", "run_ingestion", other.ID); body["status"] == "Error" || body["status"] == "Completed" {
			t.Fatalf("the %s's ingest was stopped: %v", name, body)
		}
	}
	if rig.manager.InFlight() != 2 || rig.engine.count() != 1 {
		t.Fatalf("in flight %d, engine calls %d", rig.manager.InFlight(), rig.engine.count())
	}
}

func TestDeletingAProjectStopsEveryIngestOfThatProject(t *testing.T) {
	rig := newPlatformRig(t, []string{"elitea-main"})
	a := rig.startIngest(t, "00000000-0000-0000-0000-000000000007", "00000000-0000-0000-0000-000000000070", true)
	b := rig.startIngest(t, "00000000-0000-0000-0000-000000000007", "00000000-0000-0000-0000-000000000071", true)
	foreign := rig.startIngest(t, "00000000-0000-0000-0000-000000000008", "00000000-0000-0000-0000-000000000070", true)

	if _, err := rig.deleteProject(rig.client(t, "elitea-main"), "00000000-0000-0000-0000-000000000007"); err != nil {
		t.Fatal(err)
	}
	for _, mine := range []*spi.Invocation{a, b} {
		if body, _ := rig.manager.Poll(t.Context(), "inventory", "run_ingestion", mine.ID); body["status"] != "Error" {
			t.Fatalf("the project's ingest was not stopped: %v", body)
		}
	}
	if body, _ := rig.manager.Poll(t.Context(), "inventory", "run_ingestion", foreign.ID); body["status"] == "Error" || body["status"] == "Completed" {
		t.Fatalf("another project's ingest was stopped: %v", body)
	}
}

func TestADeletionIsRefusedWhileAnIngestWillNotStop(t *testing.T) {
	rig := newPlatformRig(t, []string{"elitea-main"})
	rig.runner.StopWait = 150 * time.Millisecond
	rig.startIngest(t, "00000000-0000-0000-0000-000000000007", "00000000-0000-0000-0000-000000000070", false)
	main := rig.client(t, "elitea-main")

	_, err := rig.deleteToolkit(main, "00000000-0000-0000-0000-000000000007", "00000000-0000-0000-0000-000000000070")
	if status.Code(err) != codes.FailedPrecondition || !strings.Contains(err.Error(), "an ingest is still running; retry") {
		t.Fatalf("toolkit: %v", err)
	}
	_, err = rig.deleteProject(main, "00000000-0000-0000-0000-000000000007")
	if status.Code(err) != codes.FailedPrecondition || !strings.Contains(err.Error(), "an ingest is still running; retry") {
		t.Fatalf("project: %v", err)
	}
	if n := rig.engine.count(); n != 0 {
		t.Fatalf("the engine deleted (%d call(s)) while an ingest ran", n)
	}
}

// The engine's lease refusal is recognised by its CODE (busy), whatever its
// words and whichever way it arrives (an error line the engine client turned
// into a coded failure, or a success:false result carrying the code); only
// an engine of the previous release, which sends no code, is recognised by
// its wording, and that fallback never fires on an error that carries some
// other code.
func TestTheEnginesLeaseRefusalIsRetryable(t *testing.T) {
	rig := newPlatformRig(t, []string{"elitea-main"})
	main := rig.client(t, "elitea-main")
	expect := func(name string, want codes.Code, answer func() (map[string]any, error)) {
		t.Helper()
		rig.engine.answer = func(string, map[string]any) (map[string]any, error) { return answer() }
		if _, err := rig.deleteToolkit(main, "00000000-0000-0000-0000-000000000007", "00000000-0000-0000-0000-000000000070"); status.Code(err) != want {
			t.Errorf("%s: want %v, got %v", name, want, err)
		}
	}
	// The error-line path: the engine client wraps the line's code.
	expect("coded error, any wording", codes.FailedPrecondition, func() (map[string]any, error) {
		return nil, spi.NewCodedFailure(spi.KindRuntime, spi.CodeBusy, errors.New("the graph is held; retry"))
	})
	// The result path: a success:false result with the code.
	expect("coded result", codes.FailedPrecondition, func() (map[string]any, error) {
		return map[string]any{"success": false, "error": "held", "code": "busy"}, nil
	})
	// An engine from before the code existed: its wording, and only when
	// there is no code at all.
	legacy := "an ingestion of this Inventory toolkit is running; stop it and delete the graph again"
	expect("legacy wording, no code", codes.FailedPrecondition, func() (map[string]any, error) {
		return map[string]any{"success": false, "error": legacy}, nil
	})
	expect("legacy wording under another code", codes.Internal, func() (map[string]any, error) {
		return nil, spi.NewCodedFailure(spi.KindRuntime, "toolkit_deleted", errors.New(legacy))
	})
	// Any other engine failure is internal, not retryable.
	expect("another failure", codes.Internal, func() (map[string]any, error) {
		return map[string]any{"success": false, "error": "the store is down"}, nil
	})
	expect("a transport error", codes.Internal, func() (map[string]any, error) {
		return nil, errors.New("the engine socket is gone")
	})
}

// Nothing a user or an agent can reach deletes a graph: the tools are in no
// family, not in the descriptor, and not in the runner's tool table.
func TestNoToolkitToolDeletesAGraph(t *testing.T) {
	for _, name := range []string{"inventory_admin", "platform"} {
		if _, err := inventory.Toolkits.Resolve(name); err == nil {
			t.Errorf("family %q is admitted", name)
		}
	}
	for _, family := range inventory.Toolkits.Families {
		for _, tool := range family.Tools {
			if tool == run.DeleteGraphTool || tool == run.DeleteProjectGraphsTool {
				t.Errorf("the %s family admits %s", family.Name, tool)
			}
		}
	}
	descriptor := fmt.Sprint(inventory.Descriptor("https://host"))
	for _, tool := range []string{run.DeleteGraphTool, run.DeleteProjectGraphsTool} {
		if strings.Contains(descriptor, tool) {
			t.Errorf("the descriptor advertises %s", tool)
		}
		for _, served := range run.EngineTools() {
			if served == tool {
				t.Errorf("EngineTools serves %s as a toolkit tool", tool)
			}
		}
	}
	runner := run.NewEngineRunner(spi.Settings{Prefix: "ELITEA_INVENTORY_", EngineSocket: "/run/inventory/engine.sock"})
	for _, tool := range []string{run.DeleteGraphTool, run.DeleteProjectGraphsTool} {
		if _, ok := runner.Tools[tool]; ok {
			t.Errorf("the engine runner's tool table holds %s", tool)
		}
	}

	// A call that names the tool anyway is refused at the door, the engine
	// never reached.
	h := adminHarness(t)
	h.identity = spi.Identity{ProjectID: "7"}
	for _, tool := range []string{run.DeleteGraphTool, run.DeleteProjectGraphsTool} {
		if body, err := h.invoke("inventory", "inventory", tool, map[string]any{"parameters": map[string]any{}}); err == nil || h.lastArgs != nil {
			t.Fatalf("%s ran as a toolkit tool: %v %v", tool, body, h.lastArgs)
		}
	}
}

func adminHarness(t *testing.T) *harness {
	t.Helper()
	h := newHarness(t, map[string]run.Tool{"search_graph": answer(map[string]any{"success": true, "result": "ok"})})
	h.runner.RequireVerifiedProject = true
	h.runner.DeleteGraph = func(context.Context, map[string]any, *spi.Context) (map[string]any, error) {
		h.lastArgs = map[string]any{"called": true}
		return engineDocument(map[string]any{}), nil
	}
	return h
}

// A project deletion that met a held toolkit is not a failure: the engine
// deleted what it could and says what it left, and the service answers OK
// with complete = false and the busy toolkits, so the platform's cleanup
// records what was deleted and calls again. FAILED_PRECONDITION is kept for
// the case where nothing was deleted (the stop-ingests wait failed).
func TestAPartialProjectDeletionIsOKAndNotComplete(t *testing.T) {
	rig := newPlatformRig(t, []string{"elitea-main"})
	main := rig.client(t, "elitea-main")
	rig.engine.answer = func(tool string, arguments map[string]any) (map[string]any, error) {
		if format, _ := arguments["params"].(map[string]any)["output_format"].(string); format != "json" {
			t.Errorf("%s asked for %q, not json", tool, format)
		}
		return engineDocument(map[string]any{
			"project_id": "00000000-0000-0000-0000-000000000007", "complete": false,
			"toolkits": []string{"00000000-0000-0000-0000-000000000070"}, "busy_toolkits": []string{"00000000-0000-0000-0000-000000000071", "00000000-0000-0000-0000-000000000072"},
			"by_toolkit": []map[string]any{{"toolkit_id": "00000000-0000-0000-0000-000000000070", "entities": 5, "relations": 4, "sources": 2, "documents": 3}},
			"entities":   5, "relations": 4, "sources": 2, "documents": 3,
		}), nil
	}
	got, err := rig.deleteProject(main, "00000000-0000-0000-0000-000000000007")
	if err != nil {
		t.Fatalf("a partial deletion is OK: %v", err)
	}
	if !got.GetIncomplete() {
		t.Error("not marked incomplete, although two toolkits were held")
	}
	if fmt.Sprint(got.GetBusyToolkitIds()) != "[00000000-0000-0000-0000-000000000071 00000000-0000-0000-0000-000000000072]" || fmt.Sprint(got.GetGraphToolkitIds()) != "[00000000-0000-0000-0000-000000000070]" {
		t.Errorf("busy %v deleted %v", got.GetBusyToolkitIds(), got.GetGraphToolkitIds())
	}
	if got.GetGraphs().GetEntities() != 5 || got.GetGraphs().GetDocuments() != 3 {
		t.Errorf("totals %v", got.GetGraphs())
	}
	if len(got.GetToolkitGraphs()) != 1 || got.GetToolkitGraphs()[0].GetToolkitId() != "00000000-0000-0000-0000-000000000070" ||
		got.GetToolkitGraphs()[0].GetRemoved().GetRelations() != 4 {
		t.Errorf("per toolkit %v", got.GetToolkitGraphs())
	}

	// Complete, with two toolkits' counts.
	rig.engine.answer = func(string, map[string]any) (map[string]any, error) {
		return engineDocument(map[string]any{
			"project_id": "00000000-0000-0000-0000-000000000007", "complete": true, "toolkits": []string{"00000000-0000-0000-0000-000000000070", "00000000-0000-0000-0000-000000000071"}, "busy_toolkits": []string{},
			"by_toolkit": []map[string]any{
				{"toolkit_id": "00000000-0000-0000-0000-000000000070", "entities": 5, "relations": 4, "sources": 2, "documents": 3},
				{"toolkit_id": "00000000-0000-0000-0000-000000000071", "entities": 4, "relations": 4, "sources": 2, "documents": 3},
			},
			"entities": 9, "relations": 8, "sources": 4, "documents": 6,
		}), nil
	}
	got, err = rig.deleteProject(main, "00000000-0000-0000-0000-000000000007")
	if err != nil {
		t.Fatal(err)
	}
	if got.GetIncomplete() || len(got.GetBusyToolkitIds()) != 0 || len(got.GetToolkitGraphs()) != 2 ||
		got.GetToolkitGraphs()[1].GetRemoved().GetEntities() != 4 || got.GetGraphs().GetEntities() != 9 {
		t.Errorf("%v", got)
	}

	// An engine that says nothing about completeness (no busy list either)
	// is complete; a project with nothing left is complete too.
	rig.engine.answer = func(string, map[string]any) (map[string]any, error) {
		return engineDocument(map[string]any{"project_id": "00000000-0000-0000-0000-000000000007", "toolkits": []string{}, "entities": 0}), nil
	}
	got, err = rig.deleteProject(main, "00000000-0000-0000-0000-000000000007")
	if err != nil || got.GetIncomplete() || len(got.GetGraphToolkitIds()) != 0 {
		t.Errorf("%v %v", got, err)
	}

	// The one failure left: nothing deleted because an ingest would not stop.
	rig.runner.StopWait = 200 * time.Millisecond
	rig.startIngest(t, "7", 70, false)
	rig.engine.mu.Lock()
	before := len(rig.engine.calls)
	rig.engine.mu.Unlock()
	_, err = rig.deleteProject(main, "00000000-0000-0000-0000-000000000007")
	if status.Code(err) != codes.FailedPrecondition || !strings.Contains(err.Error(), "an ingest is still running; retry") {
		t.Fatalf("%v", err)
	}
	rig.engine.mu.Lock()
	defer rig.engine.mu.Unlock()
	if len(rig.engine.calls) != before {
		t.Errorf("the engine was asked to delete although the wait failed: %v", rig.engine.calls[before:])
	}
}
