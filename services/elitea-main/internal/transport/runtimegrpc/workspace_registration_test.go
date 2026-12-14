package runtimegrpc

import (
	"slices"
	"testing"
	"time"

	runtimev1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/runtime/v1"
)

// The cloud executor's workspace-store service (ADR-0034) is served on the
// control listener when composed, and never on the output listener.
func TestWorkspaceStoreIsRegisteredOnTheControlListenerOnly(t *testing.T) {
	certificate, roots := runtimeServerCertificate(t)
	secure, err := NewServerTLSConfig(certificate, roots)
	if err != nil {
		t.Fatal(err)
	}
	config := PrivateServerConfig{
		ControlAddress: ":9443", OutputAddress: ":9444", ContentAddress: ":9445",
		ControlTLS: secure, OutputTLS: secure.Clone(), ContentTLS: secure.Clone(),
		ControlMaxRequestBytes: 64 * 1024, ControlMaxResponseBytes: 80 * 1024,
		OutputMaxRequestBytes: 64 * 1024, OutputMaxResponseBytes: 80 * 1024,
		ControlGRPC: testGRPCServerPolicy(), OutputGRPC: testGRPCServerPolicy(),
		ContentGRPC:     testGRPCServerPolicy(),
		ShutdownTimeout: 10 * time.Second,
	}
	services := PrivateServices{
		Control:   runtimev1.UnimplementedRuntimeControlServiceServer{},
		Output:    runtimev1.UnimplementedExecutionOutputServiceServer{},
		Content:   testContentServices(),
		Workspace: runtimev1.UnimplementedWorkspaceStoreServiceServer{},
	}
	const name = "elitea.runtime.v1.WorkspaceStoreService"
	with, err := NewPrivateServerSet(config, services)
	if err != nil {
		t.Fatal(err)
	}
	info, ok := with.controlServer.GetServiceInfo()[name]
	if !ok || len(info.Methods) != 7 {
		t.Fatalf("not registered on the control listener with its seven calls: %+v", info)
	}
	if _, ok := with.outputServer.GetServiceInfo()[name]; ok {
		t.Fatal("registered on the output listener")
	}
}

// The egress proxy's audit service (ADR-0034 decision 9) is served on the
// control listener only when composed, and never on the output listener.
func TestEgressAuditIsRegisteredOnTheControlListenerOnlyWhenComposed(t *testing.T) {
	certificate, roots := runtimeServerCertificate(t)
	secure, err := NewServerTLSConfig(certificate, roots)
	if err != nil {
		t.Fatal(err)
	}
	config := PrivateServerConfig{
		ControlAddress: ":9443", OutputAddress: ":9444", ContentAddress: ":9445",
		ControlTLS: secure, OutputTLS: secure.Clone(), ContentTLS: secure.Clone(),
		ControlMaxRequestBytes: 64 * 1024, ControlMaxResponseBytes: 80 * 1024,
		OutputMaxRequestBytes: 64 * 1024, OutputMaxResponseBytes: 80 * 1024,
		ControlGRPC: testGRPCServerPolicy(), OutputGRPC: testGRPCServerPolicy(),
		ContentGRPC:     testGRPCServerPolicy(),
		ShutdownTimeout: 10 * time.Second,
	}
	services := PrivateServices{
		Control: runtimev1.UnimplementedRuntimeControlServiceServer{},
		Output:  runtimev1.UnimplementedExecutionOutputServiceServer{},
		Content: testContentServices(),
	}
	const name = "elitea.runtime.v1.EgressAuditService"
	without, err := NewPrivateServerSet(config, services)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := without.controlServer.GetServiceInfo()[name]; ok {
		t.Fatal("registered without being composed")
	}
	services.EgressAudit = runtimev1.UnimplementedEgressAuditServiceServer{}
	with, err := NewPrivateServerSet(config, services)
	if err != nil {
		t.Fatal(err)
	}
	info, ok := with.controlServer.GetServiceInfo()[name]
	if !ok {
		t.Fatal("not registered on the control listener")
	}
	var methods []string
	for _, method := range info.Methods {
		methods = append(methods, method.Name)
	}
	slices.Sort(methods)
	if !slices.Equal(methods, []string{"ReportRunSummary", "ReportSignals", "ReportUndeliveredSignals"}) {
		t.Fatalf("the control listener serves %v", methods)
	}
	if _, ok := with.outputServer.GetServiceInfo()[name]; ok {
		t.Fatal("registered on the output listener")
	}
}
