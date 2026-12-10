package indexing

import (
	"context"
	"errors"
	"math"
	"strings"
	"testing"
)

func TestCurrentIndexCancelRequestValidatesCurrentGoExecutionIdentity(t *testing.T) {
	t.Parallel()

	valid := CurrentIndexCancelRequest{
		ProjectID:   7,
		ToolkitID:   9,
		IndexName:   "documents",
		ExecutionID: "0123456789abcdef0123456789abcdef",
	}
	if err := valid.Validate(); err != nil {
		t.Fatalf("Validate() error = %v", err)
	}

	tests := map[string]CurrentIndexCancelRequest{
		"missing project":       withCurrentIndexCancel(valid, func(request *CurrentIndexCancelRequest) { request.ProjectID = 0 }),
		"project exceeds int32": withCurrentIndexCancel(valid, func(request *CurrentIndexCancelRequest) { request.ProjectID = math.MaxInt32 + 1 }),
		"missing toolkit":       withCurrentIndexCancel(valid, func(request *CurrentIndexCancelRequest) { request.ToolkitID = 0 }),
		"toolkit exceeds int32": withCurrentIndexCancel(valid, func(request *CurrentIndexCancelRequest) { request.ToolkitID = math.MaxInt32 + 1 }),
		"blank index":           withCurrentIndexCancel(valid, func(request *CurrentIndexCancelRequest) { request.IndexName = " \t" }),
		"long index": withCurrentIndexCancel(valid, func(request *CurrentIndexCancelRequest) {
			request.IndexName = strings.Repeat("x", MaxCurrentIndexNameRunes+1)
		}),
		"unsafe index":        withCurrentIndexCancel(valid, func(request *CurrentIndexCancelRequest) { request.IndexName = "docs\nnext" }),
		"arbiter UUID":        withCurrentIndexCancel(valid, func(request *CurrentIndexCancelRequest) { request.ExecutionID = "01234567-89ab-cdef-0123-456789abcdef" }),
		"uppercase execution": withCurrentIndexCancel(valid, func(request *CurrentIndexCancelRequest) { request.ExecutionID = "0123456789ABCDEF0123456789abcdef" }),
		"short execution":     withCurrentIndexCancel(valid, func(request *CurrentIndexCancelRequest) { request.ExecutionID = "0123456789abcdef" }),
		"non-hex execution":   withCurrentIndexCancel(valid, func(request *CurrentIndexCancelRequest) { request.ExecutionID = "g123456789abcdef0123456789abcdef" }),
	}
	for name, request := range tests {
		request := request
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if err := request.Validate(); !errors.Is(err, ErrInvalidCurrentIndexCancel) {
				t.Fatalf("Validate() error = %v, want %v", err, ErrInvalidCurrentIndexCancel)
			}
		})
	}
}

func TestCurrentIndexCancellationServicePreservesNoTransitionAndFailureSemantics(t *testing.T) {
	t.Parallel()

	request := CurrentIndexCancelRequest{
		ProjectID:   7,
		ToolkitID:   9,
		IndexName:   "documents",
		ExecutionID: "0123456789abcdef0123456789abcdef",
	}
	for name, test := range map[string]struct {
		storeResult   bool
		storeError    error
		registryError error
		wantResult    bool
		wantError     error
		wantRegistry  int
	}{
		"transition":    {storeResult: true, wantResult: true, wantRegistry: 1},
		"no transition": {wantRegistry: 1},
		"store failure": {storeError: errors.New("database detail"), wantError: ErrCurrentIndexCancelFailed},
		"store timeout": {storeError: context.DeadlineExceeded, wantError: context.DeadlineExceeded},
		"store cancellation": {
			storeError: context.Canceled, wantError: context.Canceled,
		},
		"registry failure": {
			storeResult: true, registryError: errors.New("database detail"),
			wantError: ErrCurrentIndexCancelFailed, wantRegistry: 1,
		},
		"registry timeout": {
			storeResult: true, registryError: context.DeadlineExceeded,
			wantError: context.DeadlineExceeded, wantRegistry: 1,
		},
	} {
		name, test := name, test
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			store := &currentIndexCancelStoreStub{result: test.storeResult, err: test.storeError}
			registry := &registryRunStopperStub{err: test.registryError}
			service, err := NewCurrentIndexCancellationService(store, registry)
			if err != nil {
				t.Fatal(err)
			}
			result, err := service.Cancel(context.Background(), request)
			if result != test.wantResult || !errors.Is(err, test.wantError) {
				t.Fatalf("Cancel() = %v, %v; want %v, %v", result, err, test.wantResult, test.wantError)
			}
			if store.calls != 1 || store.request != request {
				t.Fatalf("store calls=%d request=%+v", store.calls, store.request)
			}
			// Issue 3428: the registry row is ended after every recorded
			// Stop, a Stop that changed no desired state included (a retry,
			// or a run whose job had already ended).
			if registry.calls != test.wantRegistry || (registry.calls > 0 && registry.request != request) {
				t.Fatalf("registry calls=%d request=%+v, want %d", registry.calls, registry.request, test.wantRegistry)
			}
		})
	}
}

func TestCurrentIndexCancellationServiceRequiresTheRegistryStopper(t *testing.T) {
	t.Parallel()

	if _, err := NewCurrentIndexCancellationService(&currentIndexCancelStoreStub{}, nil); err == nil {
		t.Fatal("a cancellation service without a registry stopper was built")
	}
}

func TestCurrentIndexCancellationServiceRejectsBeforeStore(t *testing.T) {
	t.Parallel()

	store := &currentIndexCancelStoreStub{}
	registry := &registryRunStopperStub{}
	service, err := NewCurrentIndexCancellationService(store, registry)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := service.Cancel(context.Background(), CurrentIndexCancelRequest{}); !errors.Is(err, ErrInvalidCurrentIndexCancel) {
		t.Fatalf("Cancel() error = %v", err)
	}
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	valid := CurrentIndexCancelRequest{
		ProjectID:   7,
		ToolkitID:   9,
		IndexName:   "documents",
		ExecutionID: "0123456789abcdef0123456789abcdef",
	}
	if _, err := service.Cancel(cancelled, valid); !errors.Is(err, context.Canceled) {
		t.Fatalf("Cancel(cancelled) error = %v", err)
	}
	if store.calls != 0 || registry.calls != 0 {
		t.Fatalf("invalid requests reached store %d and registry %d times", store.calls, registry.calls)
	}
}

func withCurrentIndexCancel(
	request CurrentIndexCancelRequest,
	mutate func(*CurrentIndexCancelRequest),
) CurrentIndexCancelRequest {
	mutate(&request)
	return request
}

type currentIndexCancelStoreStub struct {
	request CurrentIndexCancelRequest
	result  bool
	err     error
	calls   int
}

func (s *currentIndexCancelStoreStub) RequestCurrentIndexCancellation(
	_ context.Context,
	request CurrentIndexCancelRequest,
) (bool, error) {
	s.calls++
	s.request = request
	return s.result, s.err
}

type registryRunStopperStub struct {
	request CurrentIndexCancelRequest
	err     error
	calls   int
}

func (s *registryRunStopperStub) StopRegistryRun(
	_ context.Context,
	request CurrentIndexCancelRequest,
) (bool, error) {
	s.calls++
	s.request = request
	return s.err == nil, s.err
}
