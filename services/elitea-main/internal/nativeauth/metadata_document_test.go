package nativeauth

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/egress"
)

// host is a TLS server that every name leads to.
func host(t *testing.T, handler http.HandlerFunc) http.RoundTripper {
	t.Helper()
	server := httptest.NewTLSServer(handler)
	t.Cleanup(server.Close)
	transport, _ := server.Client().Transport.(*http.Transport)
	transport = transport.Clone()
	transport.TLSClientConfig.ServerName = "example.com" // the name of the test certificate
	transport.DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, server.Listener.Addr().String())
	}
	return transport
}

const documentURL = "https://agent.example.test/client.json"

func TestReadMetadataDocument(t *testing.T) {
	good := fmt.Sprintf(`{"client_id":%q,"redirect_uris":["https://agent.example.test/cb","http://127.0.0.1/cb"],"client_name":"Agent"}`, documentURL)
	var reads atomic.Int32
	documents := NewMetadataDocuments(host(t, func(w http.ResponseWriter, _ *http.Request) {
		reads.Add(1)
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		_, _ = w.Write([]byte(good))
	}))
	now := time.Now()
	documents.now = func() time.Time { return now }
	document, err := documents.Read(t.Context(), documentURL)
	if err != nil {
		t.Fatal(err)
	}
	for uri, want := range map[string]bool{"https://agent.example.test/cb": true, "http://127.0.0.1:4711/cb": true,
		"https://agent.example.test/cb/": false, "https://agent.example.test:8443/cb": false, "": false} {
		if document.AdmitsRedirect(uri, false) != want {
			t.Errorf("admits %q = %t", uri, !want)
		}
	}
	_, _ = documents.Read(t.Context(), documentURL)
	if reads.Load() != 1 {
		t.Fatalf("%d reads within the time a document is kept", reads.Load())
	}
	now = now.Add(metadataDocumentTTL)
	_, _ = documents.Read(t.Context(), documentURL)
	if reads.Load() != 2 {
		t.Fatalf("%d reads after it", reads.Load())
	}
	if _, err := (*MetadataDocuments)(nil).Read(t.Context(), documentURL); !errors.Is(err, ErrMetadataDocument) {
		t.Fatalf("no reader: %v", err)
	}
}

func TestRefusedMetadataDocuments(t *testing.T) {
	answer := func(status int, mediaType, body string) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", mediaType)
			w.WriteHeader(status)
			_, _ = w.Write([]byte(body))
		}
	}
	good := fmt.Sprintf(`{"client_id":%q}`, documentURL)
	for name, handler := range map[string]http.HandlerFunc{
		"a redirect": func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/client.json" {
				t.Error("the redirect was followed")
			}
			http.Redirect(w, r, "/moved.json", http.StatusFound)
		},
		"an error status":    answer(http.StatusNotFound, "application/json", good),
		"another media type": answer(http.StatusOK, "text/html", good),
		"not JSON":           answer(http.StatusOK, "application/json", "<html>"),
		"another client_id":  answer(http.StatusOK, "application/json", `{"client_id":"https://agent.example.test/other.json"}`),
		"no client_id":       answer(http.StatusOK, "application/json", `{}`),
		"a too large body":   answer(http.StatusOK, "application/json", good+strings.Repeat(" ", maxMetadataDocumentBytes)),
		"a body that is slow": func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte("{"))
			w.(http.Flusher).Flush()
			<-r.Context().Done()
		},
	} {
		t.Run(name, func(t *testing.T) {
			documents := NewMetadataDocuments(host(t, handler))
			if documents.client.Timeout != metadataDocumentTimeout {
				t.Fatal("no time limit")
			}
			documents.client.Timeout = 300 * time.Millisecond
			if _, err := documents.Read(t.Context(), documentURL); !errors.Is(err, ErrMetadataDocument) {
				t.Fatalf("read = %v", err)
			}
		})
	}
}

type fixedResolver struct{ address string }

func (f fixedResolver) LookupIPAddr(context.Context, string) ([]net.IPAddr, error) {
	return []net.IPAddr{{IP: net.ParseIP(f.address)}}, nil
}

// The guard the router composes: every address that is not public is refused
// at the dial, whatever the name of the host says.
func TestTheGuardOfMetadataDocumentsRefusesInternalAddresses(t *testing.T) {
	for _, address := range []string{"127.0.0.1", "::1", "10.0.0.8", "172.16.0.1", "192.168.1.1", "169.254.169.254",
		"100.64.0.1", "fd00::1", "fe80::1", "0.0.0.0", "::ffff:127.0.0.1"} {
		refusals := 0
		guard := egress.NewForSurface(egress.SurfaceClientMetadata, nil, egress.RequireHTTPS(),
			egress.WithResolver(fixedResolver{address}),
			egress.WithRefusalObserver(func(_ context.Context, r egress.Refusal) {
				if r.Surface == egress.SurfaceClientMetadata {
					refusals++
				}
			}))
		_, err := NewMetadataDocuments(guard.RoundTripper()).Read(t.Context(), documentURL)
		if !errors.Is(err, ErrMetadataDocument) || !errors.Is(err, egress.ErrDestinationRefused) || refusals != 1 {
			t.Errorf("%s: %v with %d refusals", address, err, refusals)
		}
	}
	documents := NewMetadataDocuments(roundTripper(func(*http.Request) (*http.Response, error) {
		t.Error("a request was sent")
		return nil, errors.New("sent")
	}))
	for _, bad := range []string{"http://agent.example.test/client.json", "https://user@agent.example.test/c", "https://agent.example.test"} {
		if _, err := documents.Read(t.Context(), bad); !errors.Is(err, ErrMetadataDocument) {
			t.Errorf("%s: %v", bad, err)
		}
	}
}

type roundTripper func(*http.Request) (*http.Response, error)

func (f roundTripper) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestResolveAClientByItsDocument(t *testing.T) {
	agent := Client{ClientID: "agent", Kind: KindMCP, Enabled: true, MetadataDocumentURL: documentURL}
	registry := NewRegistry([]Client{agent, {ClientID: "app", Enabled: true}}, nil)
	if client, ok, err := registry.Resolve(t.Context(), documentURL); err != nil || !ok || client.ClientID != "agent" {
		t.Fatalf("resolve = %+v %t %v", client, ok, err)
	}
	if client, ok, _ := registry.Resolve(t.Context(), "app"); !ok || client.ClientID != "app" {
		t.Fatal("a registered id does not resolve")
	}
	for _, unknown := range []string{documentURL + "/", "https://other.example.test/client.json", "https://", ""} {
		if _, ok, _ := registry.Resolve(t.Context(), unknown); ok {
			t.Errorf("%q resolved", unknown)
		}
	}
	twin := agent
	twin.ClientID = "twin"
	if _, ok, _ := NewRegistry([]Client{agent, twin}, nil).Resolve(t.Context(), documentURL); ok {
		t.Error("an address of two clients resolved")
	}
}
