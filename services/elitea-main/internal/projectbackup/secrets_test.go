package projectbackup

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

const (
	rulesCanary  = "RulesCanaryValueAlphaZ9x8y7"
	rulesCanaryB = "RulesCanaryValueBravoQ1w2e3"
)

type rulesVault struct {
	read    []SecretItem
	taken   map[string]bool
	written []SecretItem
	failure error
}

func (v *rulesVault) ReadSecrets(_ context.Context, _ objectids.ProjectID, yield func(SecretItem) error) ([]string, error) {
	for _, item := range v.read {
		if err := yield(item); err != nil {
			return nil, err
		}
	}
	return nil, v.failure
}
func (v *rulesVault) ExistingNames(context.Context, objectids.ProjectID) (map[string]bool, error) {
	return v.taken, nil
}
func (v *rulesVault) WriteSecrets(_ context.Context, _ objectids.ProjectID, items []SecretItem) (int, error) {
	if v.failure != nil {
		return 0, v.failure
	}
	v.written = append(v.written, items...)
	return len(items), nil
}

func list(hosts ...string) *[]string { return &hosts }

// Without the filter in buildSecrets the two names the platform reads itself
// travel in the archive; this test fails then.
func TestTheNamesThePlatformReadsItselfAreNeverCarriedIntoAnArchive(t *testing.T) {
	vault := &rulesVault{read: []SecretItem{
		{Name: "secrets_header_value", Value: rulesCanary},
		{Name: "context_manager", Value: rulesCanaryB},
		{Name: "api", Value: "v", AllowedHosts: list("api.example.com")},
	}}
	s := &Service{Secrets: vault}
	built, err := s.buildSecrets(context.Background(), objectids.ProjectIDFromTestNumber(1), nil)
	if err != nil || built.Count != 1 {
		t.Fatalf("count %d err %v", built.Count, err)
	}
	if strings.Contains(string(built.Data), rulesCanary) || strings.Contains(string(built.Data), rulesCanaryB) {
		t.Fatal("a reserved secret was carried")
	}
}

// Without the filter in restoreSecrets a crafted file writes the platform's own
// keys into the target; without the checks it writes a name or a list that the
// secrets page would refuse.
func TestARestoreWritesNoReservedNameNoBadNameAndNoBadList(t *testing.T) {
	vault := &rulesVault{taken: map[string]bool{"kept": true}}
	s := &Service{Secrets: vault}
	out, err := s.restoreSecrets(context.Background(), objectids.ProjectIDFromTestNumber(2), SecretsFile{Secrets: []SecretItem{
		{Name: "secrets_header_value", Value: rulesCanary},
		{Name: "context_manager", Value: rulesCanary},
		{Name: "bad name", Value: rulesCanary},
		{Name: "bad_list", Value: rulesCanary, AllowedHosts: list("https://x.example.com/path")},
		{Name: "kept", Value: rulesCanary},
		{Name: "no_list", Value: rulesCanaryB},
		{Name: "listed", Value: rulesCanaryB, AllowedHosts: list("API.Example.com.")},
	}})
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, item := range vault.written {
		names = append(names, item.Name)
	}
	if strings.Join(names, ",") != "no_list,listed" {
		t.Fatalf("written: %v", names)
	}
	if got := vault.written[1].AllowedHosts; got == nil || (*got)[0] != "api.example.com" {
		t.Fatalf("the list was not normalised: %v", got)
	}
	if out.Invalid != 2 || len(out.Existing) != 1 || len(out.HostsMissing) != 1 || out.HostsMissing[0] != "no_list" {
		t.Fatalf("outcome: %+v", out)
	}
}

// A failure of the vault answers with a fixed text: neither a name nor a value
// nor the text of the vault's own error is in it.
func TestAFailedSecretsWriteAndReadNameNothing(t *testing.T) {
	vault := &rulesVault{
		read:    []SecretItem{{Name: "api", Value: rulesCanary}},
		failure: errors.New("vault says: " + rulesCanary + " api"),
	}
	s := &Service{Secrets: vault}
	if _, err := s.buildSecrets(context.Background(), objectids.ProjectIDFromTestNumber(1), nil); err == nil || strings.Contains(err.Error(), rulesCanary) || strings.Contains(err.Error(), "api") {
		t.Fatalf("read error: %v", err)
	}
	_, err := s.restoreSecrets(context.Background(), objectids.ProjectIDFromTestNumber(2), SecretsFile{Secrets: []SecretItem{{Name: "api", Value: rulesCanary}}})
	if err == nil || strings.Contains(err.Error(), rulesCanary) || strings.Contains(err.Error(), "api") {
		t.Fatalf("write error: %v", err)
	}
}

// A manifest that was edited by hand cannot put a bad name or a bad list into the
// reconnect list: only valid names and normalised lists come through.
func TestTheReconnectListOfAFileKeepsOnlyValidNamesAndLists(t *testing.T) {
	var m Manifest
	m.Reconnect.EnterAgain = []string{"good_name", "../bad name"}
	m.Reconnect.SecretHosts = []SecretHostsLine{
		{Name: "good_name", Hosts: []string{"API.Example.com."}},
		{Name: "other", Hosts: []string{"https://x.example.com/path"}},
		{Name: "../bad name", Hosts: []string{"a.example.com"}},
	}
	again, hosts := reconnectFromManifest(m)
	if len(again) != 1 || again[0] != "good_name" {
		t.Errorf("enter again = %v", again)
	}
	if len(hosts) != 1 || hosts[0].Name != "good_name" || hosts[0].Hosts[0] != "api.example.com" {
		t.Errorf("secret hosts = %+v", hosts)
	}
}
