package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"time"
)

// dnsLabel is a Kubernetes namespace name and an operator sink name.
var dnsLabel = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

// dnsSubdomain is one part of a Secret name.
var dnsSubdomain = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]*[a-z0-9])?(\.[a-z0-9]([-a-z0-9]*[a-z0-9])?)*$`)

func secretName(name string) bool { return len(name) <= 253 && dnsSubdomain.MatchString(name) }

// The labels of a Secret this tool creates. There is deliberately no
// app.kubernetes.io/instance label: Argo CD tracks an application's resources
// by that label by default, and would prune a Secret that no manifest renders,
// which is every Secret here. Helm does not own them either, so neither a sync
// nor an uninstall removes the keys.
var secretLabels = map[string]string{
	"app.kubernetes.io/managed-by": "elitea-key-bootstrap",
	"app.kubernetes.io/component":  "security-signal-keys",
}

const secretAnnotation = "elitea.ai/key-bootstrap"

// secretAnnotationValue tells a reader of the Secret what made it and that
// nothing will change it.
const secretAnnotationValue = "created once by elitea-key-bootstrap (ADR-0058 E0.14b); never updated by it"

// secret is the part of a Kubernetes Secret this tool reads and writes.
type secret struct {
	APIVersion string            `json:"apiVersion"`
	Kind       string            `json:"kind"`
	Metadata   secretMeta        `json:"metadata"`
	Type       string            `json:"type,omitempty"`
	Data       map[string][]byte `json:"data,omitempty"`
}

type secretMeta struct {
	Name        string            `json:"name"`
	Namespace   string            `json:"namespace,omitempty"`
	Labels      map[string]string `json:"labels,omitempty"`
	Annotations map[string]string `json:"annotations,omitempty"`
}

// secretsAPI is the slice of the Kubernetes API the tool calls.
type secretsAPI interface {
	// get returns the Secret, or errNotFound.
	get(ctx context.Context, namespace, name string) (*secret, error)
	// create POSTs the Secret, or returns errAlreadyExists on a 409.
	create(ctx context.Context, s *secret) error
}

var (
	errNotFound      = errors.New("not found")
	errAlreadyExists = errors.New("already exists")
)

// client is the in-cluster Kubernetes API over plain HTTPS.
type client struct {
	base  string
	token string
	http  *http.Client
}

func inCluster(lookup func(string) (string, bool), dir string) (*client, error) {
	host, _ := lookup("KUBERNETES_SERVICE_HOST")
	port, _ := lookup("KUBERNETES_SERVICE_PORT")
	if host == "" || port == "" {
		return nil, errors.New("KUBERNETES_SERVICE_HOST and KUBERNETES_SERVICE_PORT are not set: this runs in a pod only")
	}
	token, err := os.ReadFile(dir + "/token")
	if err != nil {
		return nil, fmt.Errorf("read the service account token: %w", err)
	}
	caPEM, err := os.ReadFile(dir + "/ca.crt")
	if err != nil {
		return nil, fmt.Errorf("read the cluster CA: %w", err)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(caPEM) {
		return nil, errors.New("the cluster CA file holds no certificate")
	}
	return &client{
		base:  "https://" + net.JoinHostPort(host, port),
		token: strings.TrimSpace(string(token)),
		http: &http.Client{
			Timeout:   30 * time.Second,
			Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}},
		},
	}, nil
}

// status is the Kubernetes Status of a refused call. Only its reason is ever
// quoted: a message can echo the object that was sent, and a POST sends keys.
type status struct {
	Reason string `json:"reason"`
}

// statusReason is a Kubernetes StatusReason: a single CamelCase word.
var statusReason = regexp.MustCompile(`^[A-Za-z]{1,64}$`)

// apiError names the call and the answer's status and reason, never a body.
func apiError(method, path string, code int, body []byte) error {
	var st status
	_ = json.Unmarshal(body, &st)
	reason := st.Reason
	if !statusReason.MatchString(reason) {
		reason = http.StatusText(code)
	}
	return fmt.Errorf("%s %s: %d %s", method, path, code, reason)
}

func (c *client) do(ctx context.Context, method, path string, body []byte) (int, []byte, error) {
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	request, err := http.NewRequestWithContext(ctx, method, c.base+path, reader)
	if err != nil {
		return 0, nil, err
	}
	request.Header.Set("Authorization", "Bearer "+c.token)
	request.Header.Set("Accept", "application/json")
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	response, err := c.http.Do(request)
	if err != nil {
		// A transport error names the call, never the body.
		var urlErr *url.Error
		if errors.As(err, &urlErr) {
			err = urlErr.Err
		}
		return 0, nil, fmt.Errorf("%s %s: %w", method, path, err)
	}
	defer func() { _ = response.Body.Close() }()
	data, err := io.ReadAll(io.LimitReader(response.Body, 1<<20))
	if err != nil {
		return 0, nil, fmt.Errorf("%s %s: read the answer", method, path)
	}
	return response.StatusCode, data, nil
}

func secretsPath(namespace string) string {
	return "/api/v1/namespaces/" + url.PathEscape(namespace) + "/secrets"
}

func (c *client) get(ctx context.Context, namespace, name string) (*secret, error) {
	path := secretsPath(namespace) + "/" + url.PathEscape(name)
	code, data, err := c.do(ctx, http.MethodGet, path, nil)
	switch {
	case err != nil:
		return nil, err
	case code == http.StatusNotFound:
		return nil, errNotFound
	case code != http.StatusOK:
		return nil, apiError(http.MethodGet, path, code, data)
	}
	var s secret
	if err := json.Unmarshal(data, &s); err != nil {
		return nil, fmt.Errorf("GET %s: the answer is not a Secret", path)
	}
	return &s, nil
}

func (c *client) create(ctx context.Context, s *secret) error {
	path := secretsPath(s.Metadata.Namespace)
	body, err := json.Marshal(s)
	if err != nil {
		return fmt.Errorf("encode the Secret %s", s.Metadata.Name)
	}
	code, data, err := c.do(ctx, http.MethodPost, path, body)
	switch {
	case err != nil:
		return err
	case code == http.StatusConflict:
		return errAlreadyExists
	case code != http.StatusCreated && code != http.StatusOK:
		return apiError(http.MethodPost, path, code, data)
	}
	return nil
}
