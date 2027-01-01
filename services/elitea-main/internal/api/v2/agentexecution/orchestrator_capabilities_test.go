package agentexecution

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	apimw "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/middleware"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/middleware/authtest"
	agentexecutionapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/agentexecution"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth/runtoken"
)

func TestStartRouteUnpinnedOrchestratorContracts(t *testing.T) {
	if CurrentOrchestratorStartContract != "agent.execute.orchestrator.v1" {
		t.Fatalf("contract drifted: %q", CurrentOrchestratorStartContract)
	}

	baseBody := func(extra string) string {
		return `{"payload":{"user_input":"hello"` + extra + `},"participant_id":null,"question_id":"ee92ccbd-3312-4c72-b20b-fddf224e7c0e","llm_settings":{"model_name":"gpt-4o","model_project_id":"00000000-0000-0000-0000-000000000007"}`
	}

	t.Run("orchestrator contract enables orchestrator on unpinned turn", func(t *testing.T) {
		useCase := &currentStartUseCaseStub{outcome: agentexecutionapp.CurrentApplicationStartOutcome{
			ExecutionID: "exec-orch", CommandID: "cmd-orch", ResponseMessageID: "resp-orch", Created: true,
		}}
		route := newCurrentStartRoute(t, useCase, allowCurrentStartPermission())
		req := httptest.NewRequest(
			http.MethodPost,
			"/api/v2/elitea_core/messages/prompt_lib/00000000-0000-0000-0000-000000000007/8bc66e50-46c4-4e2c-94ec-daec6c596ac0?execution_contract="+CurrentOrchestratorStartContract,
			strings.NewReader(baseBody("")+`,"orchestrator":{"enabled":true}}`),
		)
		req.Header.Set("Content-Type", "application/json")
		authtest.SignIn(req, "00000000-0000-0000-0000-000000000011")
		req.RemoteAddr = "10.0.0.8:43120"

		rec := httptest.NewRecorder()
		route.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK || useCase.adhocCalls != 1 || !useCase.adhocRequest.OrchestratorEnabled || useCase.adhocRequest.OrchestratorExplicitlyDisabled {
			t.Fatalf("status=%d calls=%d req=%+v body=%s", rec.Code, useCase.adhocCalls, useCase.adhocRequest, rec.Body.String())
		}
	})

	t.Run("adhoc contract respects explicit orchestrator flag", func(t *testing.T) {
		for _, tc := range []struct {
			name            string
			flag            bool
			wantEnabled     bool
			wantExplicitOff bool
		}{
			{name: "enabled", flag: true, wantEnabled: true, wantExplicitOff: false},
			{name: "disabled", flag: false, wantEnabled: false, wantExplicitOff: true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				useCase := &currentStartUseCaseStub{outcome: agentexecutionapp.CurrentApplicationStartOutcome{
					ExecutionID: "exec-adhoc", CommandID: "cmd-adhoc", ResponseMessageID: "resp-adhoc", Created: true,
				}}
				route := newCurrentStartRoute(t, useCase, allowCurrentStartPermission())
				body := baseBody("") + `,"orchestrator":{"enabled":true}}`
				if !tc.flag {
					body = baseBody("") + `,"orchestrator":{"enabled":false}}`
				}
				rec := httptest.NewRecorder()
				route.ServeHTTP(rec, currentAdhocStartRequest(body))
				if rec.Code != http.StatusOK || useCase.adhocCalls != 1 ||
					useCase.adhocRequest.OrchestratorEnabled != tc.wantEnabled ||
					useCase.adhocRequest.OrchestratorExplicitlyDisabled != tc.wantExplicitOff {
					t.Fatalf("status=%d calls=%d req=%+v body=%s", rec.Code, useCase.adhocCalls, useCase.adhocRequest, rec.Body.String())
				}
			})
		}
	})

	t.Run("rejects orchestrator on application contract and addressed_to on orchestrator contract", func(t *testing.T) {
		useCase := &currentStartUseCaseStub{}
		route := newCurrentStartRoute(t, useCase, allowCurrentStartPermission())

		appWithOrch := `{"payload":{"user_input":"hello"},"participant_id":"00000000-0000-0000-0000-000000000021","question_id":"ee92ccbd-3312-4c72-b20b-fddf224e7c0e","orchestrator":{"enabled":true}}`
		rec1 := httptest.NewRecorder()
		route.ServeHTTP(rec1, currentStartRequest(appWithOrch))
		if rec1.Code != http.StatusUnprocessableEntity || useCase.calls != 0 {
			t.Fatalf("expected 422 on app+orchestrator, got status=%d calls=%d", rec1.Code, useCase.calls)
		}

		orchAddressed := httptest.NewRequest(
			http.MethodPost,
			"/api/v2/elitea_core/messages/prompt_lib/00000000-0000-0000-0000-000000000007/8bc66e50-46c4-4e2c-94ec-daec6c596ac0?execution_contract="+CurrentOrchestratorStartContract,
			strings.NewReader(baseBody("")+`,"addressed_to":["00000000-0000-0000-0000-000000000021"]}`),
		)
		orchAddressed.Header.Set("Content-Type", "application/json")
		authtest.SignIn(orchAddressed, "00000000-0000-0000-0000-000000000011")
		rec2 := httptest.NewRecorder()
		route.ServeHTTP(rec2, orchAddressed)
		if rec2.Code != http.StatusUnprocessableEntity || useCase.adhocCalls != 0 {
			t.Fatalf("expected 422 on orchestrator+addressed_to, got status=%d calls=%d", rec2.Code, useCase.adhocCalls)
		}
	})
}

type orchestratorCapabilitiesStub struct {
	searchOut   agentexecutionapp.SearchCapabilitiesOutcome
	searchErr   error
	describeOut agentexecutionapp.DescribeCapabilityOutcome
	describeErr error
	admitOut    agentexecutionapp.AdmitDelegatedLaunchOutcome
	admitErr    error
}

func (s *orchestratorCapabilitiesStub) SearchCapabilities(_ context.Context, _ agentexecutionapp.SearchCapabilitiesRequest) (agentexecutionapp.SearchCapabilitiesOutcome, error) {
	return s.searchOut, s.searchErr
}

func (s *orchestratorCapabilitiesStub) DescribeCapability(_ context.Context, _ agentexecutionapp.DescribeCapabilityRequest) (agentexecutionapp.DescribeCapabilityOutcome, error) {
	return s.describeOut, s.describeErr
}

func (s *orchestratorCapabilitiesStub) AdmitDelegatedLaunch(_ context.Context, _ agentexecutionapp.AdmitDelegatedLaunchRequest) (agentexecutionapp.AdmitDelegatedLaunchOutcome, error) {
	return s.admitOut, s.admitErr
}

type capturingOrchestratorStub struct {
	orchestratorCapabilitiesStub
	onAdmit  func(agentexecutionapp.AdmitDelegatedLaunchRequest)
	admitOut agentexecutionapp.AdmitDelegatedLaunchOutcome
}

func (s *capturingOrchestratorStub) AdmitDelegatedLaunch(_ context.Context, req agentexecutionapp.AdmitDelegatedLaunchRequest) (agentexecutionapp.AdmitDelegatedLaunchOutcome, error) {
	if s.onAdmit != nil {
		s.onAdmit(req)
	}
	return s.admitOut, nil
}

type orchestratorRunTokenValidatorFunc func(context.Context, string, string) (auth.User, runtoken.Binding, error)

func (f orchestratorRunTokenValidatorFunc) ValidateRunToken(ctx context.Context, token, audience string) (auth.User, runtoken.Binding, error) {
	return f(ctx, token, audience)
}

func TestOrchestratorCapabilitiesAuthzMatrix(t *testing.T) {
	stub := &orchestratorCapabilitiesStub{
		searchOut: agentexecutionapp.SearchCapabilitiesOutcome{
			Items:         []agentexecutionapp.CapabilityEntry{{ID: objectids.ObjectIDFromTestNumber(5), Kind: "agent", Name: "Helper", Trust: "not_required"}},
			TotalMatching: 1,
		},
		describeOut: agentexecutionapp.DescribeCapabilityOutcome{
			ID: objectids.ObjectIDFromTestNumber(5), VersionID: objectids.ObjectIDFromTestNumber(9), Kind: "agent", Name: "Helper", Trust: "untrusted",
			SpecJSON: []byte(`{"description":"helper"}`),
		},
		admitOut: agentexecutionapp.AdmitDelegatedLaunchOutcome{
			Admitted: true, ApplicationID: objectids.ApplicationIDFromTestNumber(5), VersionID: objectids.ApplicationVersionIDFromTestNumber(9), Kind: "agent", Name: "Helper",
		},
	}

	permissions := currentStartPermissionResolverFunc(func(_ context.Context, user auth.User, _ string, projectID string) (auth.PermissionResolution, error) {
		// Owner "11" and member "12" are allowed in project 7 only. Foreign user "99" is denied; other user "13" lacks chat permission.
		if projectID != "00000000-0000-0000-0000-000000000007" {
			return auth.PermissionResolution{}, nil
		}
		switch user.UserID {
		case "00000000-0000-0000-0000-000000000011", "00000000-0000-0000-0000-000000000012":
			return auth.PermissionResolution{UserID: objectids.UserIDFromTestNumber(11), Permissions: []string{CurrentApplicationStartPermission}}, nil
		case "00000000-0000-0000-0000-000000000013":
			return auth.PermissionResolution{UserID: objectids.UserIDFromTestNumber(13), Permissions: []string{"models.chat.conversations.list"}}, nil
		default:
			return auth.PermissionResolution{}, nil
		}
	})

	runValidator := orchestratorRunTokenValidatorFunc(func(_ context.Context, token, audience string) (auth.User, runtoken.Binding, error) {
		if audience != runtoken.AudienceOrchestrator {
			return auth.User{}, runtoken.Binding{}, errors.New("wrong audience")
		}
		switch token {
		case "elmrt_project7":
			return auth.User{ID: "00000000-0000-0000-0000-000000000011", UserID: "00000000-0000-0000-0000-000000000011"}, runtoken.Binding{ProjectID: objectids.ProjectIDFromTestNumber(7), ExecutionID: "exec-1"}, nil
		case "elmrt_project8":
			return auth.User{ID: "00000000-0000-0000-0000-000000000011", UserID: "00000000-0000-0000-0000-000000000011"}, runtoken.Binding{ProjectID: objectids.ProjectIDFromTestNumber(8), ExecutionID: "exec-2"}, nil
		default:
			return auth.User{}, runtoken.Binding{}, errors.New("bad run token")
		}
	})

	route, err := NewOrchestratorCapabilitiesRoute(
		stub,
		apimw.AuthConfig{
			PrincipalValidator: currentStartPrincipalValidatorFunc(func(_ context.Context, user auth.User) (auth.User, error) {
				if user.ID == "" {
					return auth.User{}, errors.New("missing user")
				}
				return user, nil
			}),
			FormSessions: authtest.FormSessions{},
			Validator:    authtest.Tokens{},
		},
		runValidator,
		permissions,
	)
	if err != nil {
		t.Fatal(err)
	}
	internalAdmitRoute, err := NewOrchestratorAdmitLaunchRoute(
		stub,
		apimw.AuthConfig{
			PrincipalValidator: currentStartPrincipalValidatorFunc(func(_ context.Context, user auth.User) (auth.User, error) {
				if user.ID == "" {
					return auth.User{}, errors.New("missing user")
				}
				return user, nil
			}),
			FormSessions: authtest.FormSessions{},
			Validator:    authtest.Tokens{},
		},
		runValidator,
		permissions,
	)
	if err != nil {
		t.Fatal(err)
	}

	// B2: Public HTTP route MUST NOT serve /admit_launch (only internal mTLS gRPC serves unredacted launch specs).
	forgedPublicAdmit := httptest.NewRequest(
		http.MethodPost,
		"/api/v2/elitea_core/orchestrator/capabilities/00000000-0000-0000-0000-000000000007/admit_launch",
		strings.NewReader(`{"parent_execution_id":"exec-1","kind":"agent","id":"00000000-0000-0000-0000-000000000005","current_depth":1}`),
	)
	forgedPublicAdmit.Header.Set("Content-Type", "application/json")
	authtest.SignIn(forgedPublicAdmit, "00000000-0000-0000-0000-000000000011")
	publicAdmitRec := httptest.NewRecorder()
	route.ServeHTTP(publicAdmitRec, forgedPublicAdmit)
	if publicAdmitRec.Code != http.StatusNotFound && publicAdmitRec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("expected 404/405 for /admit_launch on public route, got status=%d body=%s", publicAdmitRec.Code, publicAdmitRec.Body.String())
	}

	// Unknown JSON fields are rejected (strict mixed-version decoding).
	unknownAdmit := httptest.NewRequest(
		http.MethodPost,
		"/api/v2/elitea_core/orchestrator/capabilities/00000000-0000-0000-0000-000000000007/admit_launch",
		strings.NewReader(`{"parent_execution_id":"exec-1","kind":"agent","id":"00000000-0000-0000-0000-000000000005","unexpected_field":1}`),
	)
	unknownAdmit.Header.Set("Content-Type", "application/json")
	authtest.SignIn(unknownAdmit, "00000000-0000-0000-0000-000000000011")
	unknownAdmitRec := httptest.NewRecorder()
	internalAdmitRoute.ServeHTTP(unknownAdmitRec, unknownAdmit)
	if unknownAdmitRec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for unknown field on /admit_launch, got status=%d body=%s", unknownAdmitRec.Code, unknownAdmitRec.Body.String())
	}

	// Receipt metadata fields round-trip on /admit_launch JSON.
	stub.admitOut.LaunchID = strings.Repeat("a", 64)
	stub.admitOut.LaunchDigestSHA256 = strings.Repeat("b", 64)
	stub.admitOut.DefinitionSHA256 = strings.Repeat("c", 64)
	stub.admitOut.AdmittedDepth = 3
	stub.admitOut.DurableThreadSupported = true
	receiptAdmit := httptest.NewRequest(
		http.MethodPost,
		"/api/v2/elitea_core/orchestrator/capabilities/00000000-0000-0000-0000-000000000007/admit_launch",
		strings.NewReader(`{"parent_execution_id":"exec-1","parent_generation":1,"kind":"agent","id":"00000000-0000-0000-0000-000000000005","claim_id":"claim-1","fence_token":"eHh4eHh4eHh4eHh4eHh4eHh4eHh4eHh4eHh4eHh4eHg=","call_id":"call-1","batch_event_id":"batch-1","ordinal":1,"arguments_sha256":"`+strings.Repeat("e", 64)+`"}`),
	)
	receiptAdmit.Header.Set("Content-Type", "application/json")
	authtest.SignIn(receiptAdmit, "00000000-0000-0000-0000-000000000011")
	receiptAdmitRec := httptest.NewRecorder()
	internalAdmitRoute.ServeHTTP(receiptAdmitRec, receiptAdmit)
	var admitResp map[string]any
	if receiptAdmitRec.Code != http.StatusOK || json.Unmarshal(receiptAdmitRec.Body.Bytes(), &admitResp) != nil ||
		admitResp["launch_id"] != strings.Repeat("a", 64) ||
		admitResp["launch_digest_sha256"] != strings.Repeat("b", 64) ||
		admitResp["definition_sha256"] != strings.Repeat("c", 64) ||
		admitResp["admitted_depth"] != float64(3) ||
		admitResp["durable_thread_supported"] != true {
		t.Fatalf("unexpected receipt admit JSON response: status=%d body=%s", receiptAdmitRec.Code, receiptAdmitRec.Body.String())
	}

	// The note of a search is in the answer when there is one, and only then.
	for note, want := range map[string]any{"": nil, "The project has 2 agents.": "The project has 2 agents."} {
		stub.searchOut.Note = note
		search := httptest.NewRequest(http.MethodPost,
			"/api/v2/elitea_core/orchestrator/capabilities/00000000-0000-0000-0000-000000000007/search", strings.NewReader(`{"query":"x"}`))
		search.Header.Set("Content-Type", "application/json")
		authtest.SignIn(search, "00000000-0000-0000-0000-000000000011")
		rec := httptest.NewRecorder()
		route.ServeHTTP(rec, search)
		var answer map[string]any
		if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &answer) != nil || answer["note"] != want {
			t.Errorf("search with the note %q: status=%d body=%s", note, rec.Code, rec.Body.String())
		}
	}

	// L3: whitespace-only claim_id must be forwarded untrimmed so repo fails closed
	// rather than silently degrading to legacy mode.
	var capturedReq agentexecutionapp.AdmitDelegatedLaunchRequest
	wsStub := &capturingOrchestratorStub{
		onAdmit: func(req agentexecutionapp.AdmitDelegatedLaunchRequest) { capturedReq = req },
		admitOut: agentexecutionapp.AdmitDelegatedLaunchOutcome{
			Admitted: false, RefusalCode: agentexecutionapp.LaunchRefusalDelegationMissing,
		},
	}
	wsRoute, err := NewOrchestratorAdmitLaunchRoute(wsStub, apimw.AuthConfig{
		PrincipalValidator: currentStartPrincipalValidatorFunc(func(_ context.Context, user auth.User) (auth.User, error) {
			return user, nil
		}),
		FormSessions: authtest.FormSessions{},
		Validator:    authtest.Tokens{},
	}, runValidator, permissions)
	if err != nil {
		t.Fatal(err)
	}
	wsReq := httptest.NewRequest(
		http.MethodPost,
		"/api/v2/elitea_core/orchestrator/capabilities/00000000-0000-0000-0000-000000000007/admit_launch",
		strings.NewReader(`{"parent_execution_id":"exec-1","kind":"agent","id":"00000000-0000-0000-0000-000000000005","claim_id":"   ","parent_launch_id":"   ","arguments_sha256":"   ","discovery_floor_supported":true}`),
	)
	wsReq.Header.Set("Content-Type", "application/json")
	authtest.SignIn(wsReq, "00000000-0000-0000-0000-000000000011")
	wsRec := httptest.NewRecorder()
	wsRoute.ServeHTTP(wsRec, wsReq)
	if wsRec.Code != http.StatusOK || capturedReq.ClaimID != "   " || capturedReq.ParentLaunchID != "   " || capturedReq.ArgumentsSHA256 != "   " || !capturedReq.DiscoveryFloorSupported {
		t.Fatalf("L3 whitespace fields trimmed or rejected improperly: code=%d req=%+v", wsRec.Code, capturedReq)
	}

	endpoints := []struct {
		name   string
		target http.Handler
		path   string
		body   string
	}{
		{"search", route, "/api/v2/elitea_core/orchestrator/capabilities/00000000-0000-0000-0000-000000000007/search", `{"query":"helper","limit":5}`},
		{"describe", route, "/api/v2/elitea_core/orchestrator/capabilities/00000000-0000-0000-0000-000000000007/describe", `{"kind":"agent","id":"00000000-0000-0000-0000-000000000005"}`},
		{"admit_launch", internalAdmitRoute, "/api/v2/elitea_core/orchestrator/capabilities/00000000-0000-0000-0000-000000000007/admit_launch", `{"parent_execution_id":"exec-1","kind":"agent","id":"00000000-0000-0000-0000-000000000005","current_depth":1}`},
	}

	for _, ep := range endpoints {
		t.Run(ep.name, func(t *testing.T) {
			cases := []struct {
				label      string
				userID     string
				path       string
				bearer     string
				forgedHdr  bool
				wantStatus int
			}{
				{label: "owner", userID: "00000000-0000-0000-0000-000000000011", path: ep.path, wantStatus: http.StatusOK},
				{label: "member", userID: "00000000-0000-0000-0000-000000000012", path: ep.path, wantStatus: http.StatusOK},
				{label: "other_user_no_perm", userID: "00000000-0000-0000-0000-000000000013", path: ep.path, wantStatus: http.StatusForbidden},
				{label: "foreign_project", userID: "00000000-0000-0000-0000-000000000011", path: strings.Replace(ep.path, "/00000000-0000-0000-0000-000000000007/", "/00000000-0000-0000-0000-000000000008/", 1), wantStatus: http.StatusForbidden},
				{label: "unauthenticated", userID: "", path: ep.path, wantStatus: http.StatusUnauthorized},
				{label: "forged_x_auth_header", userID: "", path: ep.path, forgedHdr: true, wantStatus: http.StatusUnauthorized},
				{label: "run_token_same_project", bearer: "elmrt_project7", path: ep.path, wantStatus: http.StatusOK},
				{label: "run_token_wrong_project", bearer: "elmrt_project8", path: ep.path, wantStatus: http.StatusForbidden},
				{label: "run_token_cross_project_target", bearer: "elmrt_project7", path: strings.Replace(ep.path, "/00000000-0000-0000-0000-000000000007/", "/00000000-0000-0000-0000-000000000008/", 1), wantStatus: http.StatusForbidden},
			}
			for _, tc := range cases {
				t.Run(tc.label, func(t *testing.T) {
					req := httptest.NewRequest(http.MethodPost, tc.path, strings.NewReader(ep.body))
					req.Header.Set("Content-Type", "application/json")
					if tc.userID != "" {
						authtest.SignIn(req, tc.userID)
					}
					if tc.bearer != "" {
						req.Header.Set("Authorization", "Bearer "+tc.bearer)
					}
					if tc.forgedHdr {
						req.Header.Set("X-Auth-User-Id", "00000000-0000-0000-0000-000000000011")
						req.Header.Set("X-Auth-Email", "forged@example.com")
					}
					rec := httptest.NewRecorder()
					ep.target.ServeHTTP(rec, req)
					if rec.Code != tc.wantStatus {
						t.Fatalf("%s/%s: got status=%d want=%d body=%s", ep.name, tc.label, rec.Code, tc.wantStatus, rec.Body.String())
					}
				})
			}
		})
	}

	// Uniform 404 when hidden/foreign/missing entity raises ErrCapabilityNotFound.
	stub.describeErr = agentexecutionapp.ErrCapabilityNotFound
	req := httptest.NewRequest(http.MethodPost, "/api/v2/elitea_core/orchestrator/capabilities/00000000-0000-0000-0000-000000000007/describe", strings.NewReader(`{"kind":"agent","id":"00000000-0000-0000-0000-000000000999"}`))
	req.Header.Set("Content-Type", "application/json")
	authtest.SignIn(req, "00000000-0000-0000-0000-000000000011")
	rec := httptest.NewRecorder()
	route.ServeHTTP(rec, req)
	var notFound map[string]string
	if rec.Code != http.StatusNotFound || json.Unmarshal(rec.Body.Bytes(), &notFound) != nil || notFound["error"] != "not_found" {
		t.Fatalf("expected uniform 404, got status=%d body=%s", rec.Code, rec.Body.String())
	}

	// Real signer enforcement: a non-orchestrator run token (Orchestrator=false) is refused
	// on orchestrator routes while an orchestrator run token (Orchestrator=true) succeeds.
	signer, err := runtoken.NewSigner(runtoken.DeriveKey([]byte("pat-signing-key")))
	if err != nil {
		t.Fatal(err)
	}
	signerValidator := orchestratorRunTokenValidatorFunc(func(_ context.Context, token, audience string) (auth.User, runtoken.Binding, error) {
		b, err := signer.Verify(token, audience)
		if err != nil {
			return auth.User{}, runtoken.Binding{}, err
		}
		return auth.User{ID: "00000000-0000-0000-0000-000000000011", UserID: "00000000-0000-0000-0000-000000000011"}, b, nil
	})
	signedAuthCfg := apimw.AuthConfig{
		PrincipalValidator: currentStartPrincipalValidatorFunc(func(_ context.Context, user auth.User) (auth.User, error) {
			return user, nil
		}),
		FormSessions: authtest.FormSessions{},
		Validator:    authtest.Tokens{},
	}
	signedRoute, err := NewOrchestratorCapabilitiesRoute(stub, signedAuthCfg, signerValidator, permissions)
	if err != nil {
		t.Fatal(err)
	}
	nonOrchTok, err := signer.Issue(runtoken.Binding{
		ExecutionID: "exec-1", Generation: 1, ClaimID: "claim-1",
		FenceToken: bytes.Repeat([]byte{1}, 32), ProjectID: objectids.ProjectIDFromTestNumber(7), UserID: objectids.UserIDFromTestNumber(11), TokenID: objectids.V4FromTestNumber[objectids.TokenID](1),
		Orchestrator: false,
	})
	if err != nil {
		t.Fatal(err)
	}
	orchTok, err := signer.Issue(runtoken.Binding{
		ExecutionID: "exec-1", Generation: 1, ClaimID: "claim-1",
		FenceToken: bytes.Repeat([]byte{1}, 32), ProjectID: objectids.ProjectIDFromTestNumber(7), UserID: objectids.UserIDFromTestNumber(11), TokenID: objectids.V4FromTestNumber[objectids.TokenID](1),
		Orchestrator: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name   string
		tok    string
		status int
	}{
		{"non_orchestrator_token_rejected", nonOrchTok, http.StatusUnauthorized},
		{"orchestrator_token_allowed", orchTok, http.StatusOK},
	} {
		r := httptest.NewRequest(http.MethodPost, "/api/v2/elitea_core/orchestrator/capabilities/00000000-0000-0000-0000-000000000007/search", strings.NewReader(`{"query":"helper","limit":5}`))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Authorization", "Bearer "+tc.tok)
		w := httptest.NewRecorder()
		signedRoute.ServeHTTP(w, r)
		if w.Code != tc.status {
			t.Fatalf("%s: got status=%d want=%d body=%s", tc.name, w.Code, tc.status, w.Body.String())
		}
	}
}
