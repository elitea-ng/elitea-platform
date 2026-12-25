package material

// #3970: the callback block names the model the engine answers with. The
// host overlays a truthy tool argument on the toolkit configuration, so a
// tool-level llm_model is what the engine uses; the minted block must name
// it too, and a model the caller chose must be in the project's catalogue.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	configurationapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/configurations"
)

// countingMinter counts its mints: a refused model must leave none behind.
type countingMinter struct{ mints int }

func (m *countingMinter) Mint(context.Context, objectids.UserID, objectids.ProjectID, string, time.Duration) (Grant, error) {
	m.mints++
	return Grant{Bearer: "b", UUID: "u"}, nil
}
func (*countingMinter) Revoke(context.Context, objectids.UserID, string) error { return nil }

// availabilityStub answers from a fixed set and counts its reads.
type availabilityStub struct {
	models map[string]bool
	err    error
	reads  int
}

func (s *availabilityStub) ModelReasoning(context.Context, objectids.ProjectID, string) (Reasoning, error) {
	return Reasoning{}, nil
}

func (s *availabilityStub) ModelAvailable(_ context.Context, _ objectids.ProjectID, model string) (bool, error) {
	s.reads++
	return s.models[model], s.err
}

func settledModel(t *testing.T, rewritten []byte) string {
	t.Helper()
	var out struct {
		Configuration struct {
			Parameters struct {
				LLMSettings map[string]any `json:"llm_settings"`
			} `json:"parameters"`
		} `json:"configuration"`
	}
	if err := json.Unmarshal(rewritten, &out); err != nil {
		t.Fatal(err)
	}
	model, _ := out.Configuration.Parameters.LLMSettings["model_name"].(string)
	return model
}

func TestSettleNamesTheModelTheEngineAnswersWith(t *testing.T) {
	const configured = `{"configuration":{"parameters":{"llm_model":"toolkit-model"}},"parameters":`
	for name, tc := range map[string]struct {
		tool       string
		catalogue  *availabilityStub
		wantModel  string
		wantErr    error
		wantReads  int
		wantMinted bool
	}{
		"the tool's model wins": {
			tool: `{"llm_model":"chosen"}`, catalogue: &availabilityStub{models: map[string]bool{"chosen": true}},
			wantModel: "chosen", wantReads: 1, wantMinted: true,
		},
		"no tool model falls back to the configuration": {
			tool: `{"question":"q"}`, catalogue: &availabilityStub{},
			wantModel: "toolkit-model", wantMinted: true,
		},
		"an empty tool model falls back to the configuration": {
			tool: `{"llm_model":"  "}`, catalogue: &availabilityStub{},
			wantModel: "toolkit-model", wantMinted: true,
		},
		"the configured model needs no check": {
			tool: `{"llm_model":"toolkit-model"}`, catalogue: &availabilityStub{},
			wantModel: "toolkit-model", wantMinted: true,
		},
		"a model outside the catalogue is refused": {
			tool: `{"llm_model":"elsewhere"}`, catalogue: &availabilityStub{models: map[string]bool{"chosen": true}},
			wantErr: ErrModelNotAvailable, wantReads: 1,
		},
		"an unreadable catalogue admits nothing": {
			tool: `{"llm_model":"chosen"}`, catalogue: &availabilityStub{models: map[string]bool{"chosen": true}, err: errors.New("down")},
			wantErr: ErrSourceUnavailable, wantReads: 1,
		},
	} {
		t.Run(name, func(t *testing.T) {
			minter := &countingMinter{}
			rewrite := CallbackOnly("inventory", minter, tc.catalogue, PlatformRouteBase, time.Minute)
			rewritten, _, err := rewrite(context.Background(), strings.NewReader(configured+tc.tool+"}"), objectids.ProjectIDFromTestNumber(7), objectids.UserIDFromTestNumber(3))
			if tc.wantErr != nil {
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("err = %v, want %v", err, tc.wantErr)
				}
			} else if err != nil {
				t.Fatal(err)
			} else if got := settledModel(t, rewritten); got != tc.wantModel {
				t.Fatalf("model_name = %q, want %q", got, tc.wantModel)
			}
			if (minter.mints == 1) != tc.wantMinted {
				t.Fatalf("mints = %d, want minted=%v", minter.mints, tc.wantMinted)
			}
			if tc.catalogue.reads != tc.wantReads {
				t.Fatalf("catalogue reads = %d, want %d", tc.catalogue.reads, tc.wantReads)
			}
		})
	}
}

// The engine also reads `toolkit_configuration_llm_model` after
// `llm_model`, and the host overlays that key from the tool arguments too.
// A caller choosing through it is checked like one choosing through
// `llm_model`; the configuration's `llm_model` still wins over it, as in the
// engine.
func TestTheSecondModelKeyIsCheckedToo(t *testing.T) {
	for name, tc := range map[string]struct {
		body      string
		wantModel string
		wantErr   error
		wantReads int
	}{
		"chosen through the second key with no configured model": {
			body:    `{"configuration":{"parameters":{}},"parameters":{"toolkit_configuration_llm_model":"elsewhere"}}`,
			wantErr: ErrModelNotAvailable, wantReads: 1,
		},
		"admitted through the second key": {
			body:      `{"configuration":{"parameters":{}},"parameters":{"toolkit_configuration_llm_model":"chosen"}}`,
			wantModel: "chosen", wantReads: 1,
		},
		"the configured llm_model outranks the second key": {
			body:      `{"configuration":{"parameters":{"llm_model":"toolkit-model"}},"parameters":{"toolkit_configuration_llm_model":"elsewhere"}}`,
			wantModel: "toolkit-model",
		},
	} {
		t.Run(name, func(t *testing.T) {
			catalogue := &availabilityStub{models: map[string]bool{"chosen": true}}
			rewrite := CallbackOnly("inventory", &countingMinter{}, catalogue, PlatformRouteBase, time.Minute)
			rewritten, _, err := rewrite(context.Background(), strings.NewReader(tc.body), objectids.ProjectIDFromTestNumber(7), objectids.UserIDFromTestNumber(3))
			switch {
			case tc.wantErr != nil:
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("err = %v, want %v", err, tc.wantErr)
				}
			case err != nil:
				t.Fatal(err)
			case settledModel(t, rewritten) != tc.wantModel:
				t.Fatalf("model_name = %q, want %q", settledModel(t, rewritten), tc.wantModel)
			}
			if catalogue.reads != tc.wantReads {
				t.Fatalf("catalogue reads = %d, want %d", catalogue.reads, tc.wantReads)
			}
		})
	}
}

// A refused model is a rejection (4xx), not an outage.
func TestARefusedModelIsARejection(t *testing.T) {
	if !errors.Is(ErrModelNotAvailable, ErrRejected) {
		t.Fatal("ErrModelNotAvailable must wrap ErrRejected")
	}
}

// Without a catalogue reader a chosen model cannot be checked, so it is not
// used; a call that chooses none is unchanged.
func TestNoCatalogueAdmitsNoChosenModel(t *testing.T) {
	minter := &countingMinter{}
	rewrite := CallbackOnly("inventory", minter, nil, PlatformRouteBase, time.Minute)
	body := `{"configuration":{"parameters":{"llm_model":"toolkit-model"}},"parameters":{"llm_model":"chosen"}}`
	if _, _, err := rewrite(context.Background(), strings.NewReader(body), objectids.ProjectIDFromTestNumber(7), objectids.UserIDFromTestNumber(3)); !errors.Is(err, ErrSourceUnavailable) {
		t.Fatalf("err = %v, want ErrSourceUnavailable", err)
	}
	body = `{"configuration":{"parameters":{"llm_model":"toolkit-model"}},"parameters":{}}`
	rewritten, _, err := rewrite(context.Background(), strings.NewReader(body), objectids.ProjectIDFromTestNumber(7), objectids.UserIDFromTestNumber(3))
	if err != nil || settledModel(t, rewritten) != "toolkit-model" || minter.mints != 1 {
		t.Fatalf("(%s, %v), mints %d", rewritten, err, minter.mints)
	}
}

// The composition root's minter carries the catalogue; CatalogueReasoning
// answers availability from the same resolution as the reasoning control.
func TestTheCarriedCatalogueChecksTheChosenModel(t *testing.T) {
	reader := CatalogueReasoning{PublicProjectID: objectids.ProjectIDFromTestNumber(1), Models: catalogueStub{items: []configurationapp.CurrentModelCatalogItem{
		{Name: "shared", ProjectID: objectids.ProjectIDFromTestNumber(1)},
		{Name: "own", ProjectID: objectids.ProjectIDFromTestNumber(7)},
	}}}
	minter := WithModelReasoning(&countingMinter{}, reader)
	rewrite := CallbackOnly("inventory", minter, nil, PlatformRouteBase, time.Minute)
	for model, admitted := range map[string]bool{"shared": true, "own": true, "missing": false} {
		body := `{"configuration":{"parameters":{"llm_model":"toolkit-model"}},"parameters":{"llm_model":"` + model + `"}}`
		rewritten, _, err := rewrite(context.Background(), strings.NewReader(body), objectids.ProjectIDFromTestNumber(7), objectids.UserIDFromTestNumber(3))
		switch {
		case admitted && (err != nil || settledModel(t, rewritten) != model):
			t.Errorf("%s: (%s, %v), want it admitted", model, rewritten, err)
		case !admitted && !errors.Is(err, ErrModelNotAvailable):
			t.Errorf("%s: err = %v, want ErrModelNotAvailable", model, err)
		}
	}
	// A reader without availability is no catalogue.
	rewrite = CallbackOnly("inventory", WithModelReasoning(&countingMinter{}, &reasoningStub{}), nil, PlatformRouteBase, time.Minute)
	body := `{"configuration":{"parameters":{"llm_model":"toolkit-model"}},"parameters":{"llm_model":"chosen"}}`
	if _, _, err := rewrite(context.Background(), strings.NewReader(body), objectids.ProjectIDFromTestNumber(7), objectids.UserIDFromTestNumber(3)); !errors.Is(err, ErrSourceUnavailable) {
		t.Fatalf("err = %v, want ErrSourceUnavailable", err)
	}
}

// Every facade answers a refused model alike: the shared mapping runs before
// the facade's own, which still maps everything else.
func TestTheSharedStatusMapsARefusedModelBeforeTheFacade(t *testing.T) {
	own := func(error) (int, string) { return http.StatusServiceUnavailable, "own" }
	refused := fmt.Errorf("%w: %q", ErrModelNotAvailable, "elsewhere")
	if status, message := Status(refused, own); status != http.StatusBadRequest ||
		!strings.HasPrefix(message, "Model not available") {
		t.Fatalf("refused model = (%d, %q)", status, message)
	}
	if status, message := Status(ErrRejected, own); status != http.StatusServiceUnavailable || message != "own" {
		t.Fatalf("other error = (%d, %q), want the facade's own", status, message)
	}
}
