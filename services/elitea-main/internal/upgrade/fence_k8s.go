package upgrade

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
	"strconv"
	"strings"
	"time"
)

// The fence on Kubernetes. Only the standard library: a small REST client for
// the few calls the fence makes. No client-go.
//
// Which workloads (design section 5). Old pods carry no label that this release
// invented, so the rule uses what every released chart already sets: in the
// release namespace, with app.kubernetes.io/instance=<release>, every
// Deployment, every CronJob and every running Job, except the upgrade jobs
// themselves (the label LabelExempt). A Deployment counts when the label is on
// the Deployment OR on its pod template: the sandbox supervisor of 7.11, 8.1 and
// 9.0.0 carries it on its pods only (issue 4766). A StatefulSet or a DaemonSet is never
// touched: NATS and Qdrant are StatefulSets of subcharts, so the stores are
// exempt by kind and no list of names is needed.
//
// The rights that the Role must grant (WP7 renders it; Probe asks for each):
//
//	deployments            get, list
//	deployments/scale      get, patch
//	cronjobs               get, list, patch
//	jobs                   get, list, delete
//	pods                   get, list
//	scaledobjects (keda)   get, list, patch      only when the KEDA CRD exists
//
// A pod, Deployment, CronJob, Job or ScaledObject that carries
// LabelExempt=ExemptValue is never stopped and never counted as a writer. The
// chart sets it on the upgrade, upgrade-open, watchdog and cleanup workloads,
// on the object and on the pod template.
const (
	// LabelInstance is the label every released chart sets on its workloads.
	LabelInstance = "app.kubernetes.io/instance"
	// LabelName is the name label of a workload: elitea-main, elitea-scheduler.
	LabelName = "app.kubernetes.io/name"
	// LabelChart is the label Helm sets on the objects of a chart: <name>-<version>.
	LabelChart = "helm.sh/chart"
	// LabelExempt marks the workloads of the upgrade itself.
	LabelExempt = "elitea.ai/upgrade-exempt"
	// ExemptValue is the value of LabelExempt.
	ExemptValue = "true"
	// AnnotationKedaPause pauses a ScaledObject at the given replica count.
	AnnotationKedaPause = "autoscaling.keda.sh/paused-replicas"

	// EnvOpenReplicas is a JSON object, deployment name to replica count: what
	// the new manifest renders. The open step scales to it. The chart sets it.
	EnvOpenReplicas = "ELITEA_UPGRADE_OPEN_REPLICAS"
	// EnvOpenWaves is a JSON object, deployment name to the wave (0, 1) in which
	// the start step brings it up: the order of the sync (Argo CD) or of the
	// post-upgrade hooks (Helm). A name that is missing is wave 0. The chart sets it.
	EnvOpenWaves = "ELITEA_UPGRADE_OPEN_WAVES"
	// EnvOpenImages is a JSON object, deployment name to the image of its main
	// container in the NEW manifest. A Deployment whose pod template does not
	// carry exactly that image is still the old version: the start step waits
	// for it and the open step refuses it. The chart sets it.
	EnvOpenImages = "ELITEA_UPGRADE_OPEN_IMAGES"
	// EnvOpenCronJobs is a JSON array of the names of the CronJobs that the new
	// manifest renders (not the upgrade's own). When it is set, the open step
	// unsuspends only these: a saved CronJob that the manifest does not render
	// stays suspended. When it is not set, every saved CronJob is unsuspended.
	// The chart sets it.
	EnvOpenCronJobs = "ELITEA_UPGRADE_OPEN_CRONJOBS"
	// EnvVerifyImages turns the check of the new version off when it is "false".
	// The start steps and the open step then do not compare images and say so once.
	// The chart sets it from upgrade.verifyImages.
	EnvVerifyImages = "ELITEA_UPGRADE_VERIFY_IMAGES"
	// EnvExempt is a comma list of Deployment names that the fence leaves running
	// although they carry the instance label: the operator and the metrics server
	// of the subcharts (KEDA, the metrics adapter). They write nothing, and the
	// pause of the ScaledObjects needs the operator. The chart sets it.
	EnvExempt = "ELITEA_UPGRADE_EXEMPT"
	// EnvLastStop is a comma list of workload names that stop in wave two. The
	// default is elitea-main, elitea-scheduler and elitea-pgbouncer, the
	// generated names of the chart.
	EnvLastStop = "ELITEA_UPGRADE_LAST_STOP"
	// EnvRelease is the Helm release name: the value of LabelInstance. It is
	// read from the labels of the job's own pod when the variable is not set.
	EnvRelease = "ELITEA_UPGRADE_RELEASE"
)

const (
	saDir        = "/var/run/secrets/kubernetes.io/serviceaccount"
	kubeTimeout  = 30 * time.Second
	maxKubeBody  = 32 << 20
	maxErrorBody = 512
)

// KubeConfig is how the fence reaches the cluster.
type KubeConfig struct {
	// Server is the base URL of the API server, without a trailing slash.
	Server    string
	Namespace string
	// Release is the value of the instance label.
	Release string
	// TokenFile is read on every call: a bound token is rotated.
	TokenFile string
	// Client carries the CA of the cluster.
	Client *http.Client
	// Self is the name of the job's own pod. It is never counted as a writer.
	Self string
	// LastStop names the workloads of wave two.
	LastStop string
	// OpenReplicas is what the new manifest renders, by Deployment name.
	OpenReplicas map[string]int
	// OpenWaves is the start wave of each Deployment (see EnvOpenWaves).
	OpenWaves map[string]int
	// OpenImages is the image of the new version by Deployment (see EnvOpenImages).
	OpenImages map[string]string
	// OpenCronJobs is the set of CronJobs of the new manifest (see EnvOpenCronJobs);
	// nil means that the manifest did not say.
	OpenCronJobs map[string]bool
	// SkipImageCheck turns the comparison of images off (see EnvVerifyImages).
	SkipImageCheck bool
	// Exempt names Deployments that stay running (see EnvExempt).
	Exempt []string
	// Extra is an extra health check of the open step (WP9 adds the real calls).
	Extra func(ctx context.Context, env Env) error
	// Poll is how long to wait between two looks (default one second).
	Poll time.Duration
}

// KubeConfigFromEnv reads the in-cluster settings. Nothing is called.
func KubeConfigFromEnv(lookup func(string) (string, bool)) (KubeConfig, error) {
	host, _ := lookup("KUBERNETES_SERVICE_HOST")
	port, _ := lookup("KUBERNETES_SERVICE_PORT")
	if host == "" || port == "" {
		return KubeConfig{}, fmt.Errorf("%w: KUBERNETES_SERVICE_HOST and KUBERNETES_SERVICE_PORT are not set: this is not a pod", ErrUsage)
	}
	ns, err := os.ReadFile(saDir + "/namespace")
	if err != nil {
		return KubeConfig{}, Refusef("the namespace of the pod cannot be read (is the service account token mounted?): %v", err)
	}
	ca, err := os.ReadFile(saDir + "/ca.crt")
	if err != nil {
		return KubeConfig{}, Refusef("the cluster CA cannot be read (is the service account token mounted?): %v", err)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(ca) {
		return KubeConfig{}, Refusef("the cluster CA in %s/ca.crt is not valid", saDir)
	}
	cfg := KubeConfig{
		Server:    "https://" + net.JoinHostPort(host, port),
		Namespace: strings.TrimSpace(string(ns)),
		TokenFile: saDir + "/token",
		Client: &http.Client{
			Timeout:   kubeTimeout,
			Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}},
		},
	}
	cfg.Release, _ = lookup(EnvRelease)
	cfg.Self, _ = lookup("HOSTNAME")
	cfg.LastStop, _ = lookup(EnvLastStop)
	if raw, ok := lookup(EnvExempt); ok {
		for _, n := range strings.Split(raw, ",") {
			if n = strings.TrimSpace(n); n != "" {
				cfg.Exempt = append(cfg.Exempt, n)
			}
		}
	}
	if raw, ok := lookup(EnvOpenReplicas); ok && strings.TrimSpace(raw) != "" {
		if err := json.Unmarshal([]byte(raw), &cfg.OpenReplicas); err != nil {
			return KubeConfig{}, fmt.Errorf("%w: %s is not a JSON object of replica counts", ErrUsage, EnvOpenReplicas)
		}
		for name, n := range cfg.OpenReplicas {
			if n < 0 {
				return KubeConfig{}, fmt.Errorf("%w: %s: %s has a negative count", ErrUsage, EnvOpenReplicas, name)
			}
		}
	}
	if err := readStartEnv(lookup, &cfg); err != nil {
		return KubeConfig{}, err
	}
	return cfg, nil
}

// readStartEnv reads the two settings of the start step: the wave and the image
// of each Deployment in the new manifest.
func readStartEnv(lookup func(string) (string, bool), cfg *KubeConfig) error {
	if raw, ok := lookup(EnvOpenWaves); ok && strings.TrimSpace(raw) != "" {
		if err := json.Unmarshal([]byte(raw), &cfg.OpenWaves); err != nil {
			return fmt.Errorf("%w: %s is not a JSON object of wave numbers", ErrUsage, EnvOpenWaves)
		}
		for name, n := range cfg.OpenWaves {
			if n < 0 {
				return fmt.Errorf("%w: %s: %s has a negative wave", ErrUsage, EnvOpenWaves, name)
			}
		}
	}
	if raw, ok := lookup(EnvOpenImages); ok && strings.TrimSpace(raw) != "" {
		if err := json.Unmarshal([]byte(raw), &cfg.OpenImages); err != nil {
			return fmt.Errorf("%w: %s is not a JSON object of images", ErrUsage, EnvOpenImages)
		}
	}
	if raw, ok := lookup(EnvOpenCronJobs); ok && strings.TrimSpace(raw) != "" {
		var names []string
		if err := json.Unmarshal([]byte(raw), &names); err != nil {
			return fmt.Errorf("%w: %s is not a JSON array of names", ErrUsage, EnvOpenCronJobs)
		}
		cfg.OpenCronJobs = map[string]bool{}
		for _, n := range names {
			cfg.OpenCronJobs[n] = true
		}
	}
	if raw, ok := lookup(EnvVerifyImages); ok && strings.TrimSpace(raw) != "" {
		verify, err := strconv.ParseBool(strings.TrimSpace(raw))
		if err != nil {
			return fmt.Errorf("%w: %s is not true or false", ErrUsage, EnvVerifyImages)
		}
		cfg.SkipImageCheck = !verify
	}
	return nil
}

// NewKubeFence is the fence and the opener for Kubernetes. It does no I/O.
func NewKubeFence(cfg KubeConfig) (Fence, Opener) {
	f := newFence(newKubePlatform(cfg))
	return f, f
}

func newKubePlatform(cfg KubeConfig) *kubePlatform {
	p := &kubePlatform{cfg: cfg, exemptNames: map[string]bool{}, last: parseWaveSet(cfg.LastStop, "elitea-main", "elitea-scheduler", "elitea-pgbouncer"), sleep: sleepCtx, poll: time.Second}
	if cfg.Poll > 0 {
		p.poll = cfg.Poll
	}
	for _, n := range cfg.Exempt {
		p.exemptNames[n] = true
	}
	return p
}

type kubePlatform struct {
	cfg   KubeConfig
	last  waveSet
	sleep func(context.Context, time.Duration) error
	poll  time.Duration
	// release is the instance label value, found once.
	release string
	// exemptNames are the names of cfg.Exempt.
	exemptNames map[string]bool
	// selfJob is the name of the Job that owns the job's own pod (read once).
	selfJob     string
	selfJobDone bool
}

func (k *kubePlatform) name() string { return "kubernetes" }

/* ── the REST client ───────────────────────────────────────────────────── */

// ownCharts are the names of the charts that this platform has released, read
// from deploy/helm at v7.0.0, v7.11.0, v8.1.0 and v9.0.0 and from the history of
// the chart directory: the platform chart, the sandbox runtime chart, the
// subcharts it depends on, and the charts that older releases shipped apart. A
// Deployment of one of them that the new chart no longer renders is still ours:
// it is stopped, and the log says so.
var ownCharts = map[string]bool{
	"elitea": true, "elitea-sandbox-runtime": true,
	"nats": true, "qdrant": true, "keda": true, "prometheus-adapter": true,
	"elitea-main": true, "elitea-web": true, "elitea-scheduler": true, "elitea-llm-gateway": true,
	"otel-collector": true, "nats-bootstrap": true,
	"elitea-deepwiki": true, "elitea-inventory": true, "elitea-worker-python": true, "elitea-pgbouncer": true,
}

var chartVersion = regexp.MustCompile(`^(.+?)-v?\d+\.\d+`)

// chartOf is the chart name in a helm.sh/chart label ("rustfs-0.8.0" is "rustfs").
func chartOf(label string) string {
	if m := chartVersion.FindStringSubmatch(label); m != nil {
		return m[1]
	}
	return label
}

type kubeError struct {
	Method, Path string
	Status       int
	Message      string
}

func (e *kubeError) Error() string {
	return fmt.Sprintf("%s %s: HTTP %d: %s", e.Method, e.Path, e.Status, e.Message)
}

func isStatus(err error, code int) bool {
	var ke *kubeError
	return errors.As(err, &ke) && ke.Status == code
}

// do makes one call. It never puts the token in an error.
func (k *kubePlatform) do(ctx context.Context, method, path string, query url.Values, contentType string, body any, out any) error {
	var rd io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rd = bytes.NewReader(raw)
	}
	u := strings.TrimRight(k.cfg.Server, "/") + path
	if len(query) > 0 {
		u += "?" + query.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, method, u, rd)
	if err != nil {
		return err
	}
	if k.cfg.TokenFile != "" {
		tok, err := os.ReadFile(k.cfg.TokenFile)
		if err != nil {
			return fmt.Errorf("read the service account token: %w", err)
		}
		req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(string(tok)))
	}
	req.Header.Set("Accept", "application/json")
	if body != nil {
		if contentType == "" {
			contentType = "application/json"
		}
		req.Header.Set("Content-Type", contentType)
	}
	client := k.cfg.Client
	if client == nil {
		client = http.DefaultClient
	}
	resp, err := client.Do(req)
	if err != nil {
		// A url.Error holds the URL, which holds no secret: the token is a header.
		return fmt.Errorf("%s %s: %w", method, path, err)
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxKubeBody))
	if err != nil {
		return fmt.Errorf("%s %s: read the answer: %w", method, path, err)
	}
	if resp.StatusCode >= 300 {
		msg := strings.TrimSpace(string(data))
		var st struct {
			Message string `json:"message"`
		}
		if json.Unmarshal(data, &st) == nil && st.Message != "" {
			msg = st.Message
		}
		if len(msg) > maxErrorBody {
			msg = msg[:maxErrorBody]
		}
		return &kubeError{Method: method, Path: path, Status: resp.StatusCode, Message: msg}
	}
	if out != nil {
		if err := json.Unmarshal(data, out); err != nil {
			return fmt.Errorf("%s %s: the answer is not JSON: %w", method, path, err)
		}
	}
	return nil
}

const mergePatch = "application/merge-patch+json"

/* ── the objects, only the fields that are read ────────────────────────── */

type objMeta struct {
	Name              string            `json:"name"`
	Labels            map[string]string `json:"labels"`
	Annotations       map[string]string `json:"annotations"`
	DeletionTimestamp *time.Time        `json:"deletionTimestamp"`
	OwnerReferences   []struct {
		Kind string `json:"kind"`
		Name string `json:"name"`
	} `json:"ownerReferences"`
	Generation int64 `json:"generation"`
}

type list[T any] struct {
	Items []T `json:"items"`
}

type deployment struct {
	Metadata objMeta `json:"metadata"`
	Spec     struct {
		Replicas *int `json:"replicas"`
		Template struct {
			Metadata objMeta `json:"metadata"`
			Spec     struct {
				Containers []struct {
					Image string `json:"image"`
				} `json:"containers"`
			} `json:"spec"`
		} `json:"template"`
	} `json:"spec"`
	Status struct {
		ReadyReplicas      int   `json:"readyReplicas"`
		UpdatedReplicas    int   `json:"updatedReplicas"`
		ObservedGeneration int64 `json:"observedGeneration"`
	} `json:"status"`
}

type cronJob struct {
	Metadata objMeta `json:"metadata"`
	Spec     struct {
		Suspend *bool `json:"suspend"`
	} `json:"spec"`
}

type job struct {
	Metadata objMeta `json:"metadata"`
	Status   struct {
		Conditions []struct {
			Type   string `json:"type"`
			Status string `json:"status"`
		} `json:"conditions"`
	} `json:"status"`
}

type pod struct {
	Metadata objMeta `json:"metadata"`
	Status   struct {
		Phase string `json:"phase"`
	} `json:"status"`
}

type scaledObject struct {
	Metadata objMeta `json:"metadata"`
	Spec     struct {
		ScaleTargetRef struct {
			Name string `json:"name"`
		} `json:"scaleTargetRef"`
	} `json:"spec"`
}

func labelExempt(m objMeta) bool { return m.Labels[LabelExempt] == ExemptValue }

// deployments lists the Deployments of the release: the ones with the instance
// label on themselves or on their pod template. The API cannot select on the
// template, so every Deployment of the namespace is read and the label is
// checked here. The exempt rules are not applied: skip does that.
func (k *kubePlatform) deployments(ctx context.Context) ([]deployment, error) {
	var all list[deployment]
	if err := k.do(ctx, http.MethodGet, k.deploymentsPath(), nil, "", nil, &all); err != nil {
		return nil, fmt.Errorf("list the Deployments: %w", err)
	}
	var out []deployment
	for _, d := range all.Items {
		if d.Metadata.Labels[LabelInstance] == k.release || d.Spec.Template.Metadata.Labels[LabelInstance] == k.release {
			out = append(out, d)
		}
	}
	return out, nil
}

// skipDeployment is skip for a Deployment: the exempt label on its pod template
// counts as much as one on the object, because that is where a chart that
// labels pods only puts it.
func (k *kubePlatform) skipDeployment(ctx context.Context, d deployment) bool {
	return labelExempt(d.Spec.Template.Metadata) || k.skip(ctx, d.Metadata)
}

// skip says that the fence leaves this object alone: it carries the exempt
// label, it is named in EnvExempt, or it is the Job that owns the job's own pod.
// The last rule holds even when a label is missing: the upgrade must never stop
// itself, because that would delete the run it is part of.
func (k *kubePlatform) skip(ctx context.Context, m objMeta) bool {
	if labelExempt(m) || k.exemptNames[m.Name] {
		return true
	}
	return m.Name != "" && m.Name == k.ownJob(ctx)
}

// ownJob is the name of the Job that owns the job's own pod. A pod that cannot
// be read has none: the label is then the only rule.
func (k *kubePlatform) ownJob(ctx context.Context) string {
	if k.selfJobDone || k.cfg.Self == "" {
		return k.selfJob
	}
	k.selfJobDone = true
	var me pod
	if err := k.do(ctx, http.MethodGet, k.podsPath()+"/"+url.PathEscape(k.cfg.Self), nil, "", nil, &me); err != nil {
		return ""
	}
	for _, o := range me.Metadata.OwnerReferences {
		if o.Kind == "Job" {
			k.selfJob = o.Name
		}
	}
	return k.selfJob
}

func (j job) finished() bool {
	for _, c := range j.Status.Conditions {
		if (c.Type == "Complete" || c.Type == "Failed") && c.Status == "True" {
			return true
		}
	}
	return false
}

// kubeState is what Record saves of each kind.
type kubeState struct {
	Replicas *int   `json:"replicas,omitempty"`
	Suspend  *bool  `json:"suspend,omitempty"`
	Had      *bool  `json:"had,omitempty"`
	Value    string `json:"value,omitempty"`
}

func rawState(s kubeState) json.RawMessage {
	raw, _ := json.Marshal(s)
	return raw
}

func stateOf(it Item) kubeState {
	var s kubeState
	_ = json.Unmarshal(it.State, &s)
	return s
}

func boolPtr(b bool) *bool { return &b }

/* ── paths ─────────────────────────────────────────────────────────────── */

func (k *kubePlatform) selector() url.Values {
	return url.Values{"labelSelector": {LabelInstance + "=" + k.release}}
}

func (k *kubePlatform) ns(group, resource string) string {
	if group == "" {
		return "/api/v1/namespaces/" + url.PathEscape(k.cfg.Namespace) + "/" + resource
	}
	return "/apis/" + group + "/namespaces/" + url.PathEscape(k.cfg.Namespace) + "/" + resource
}

func (k *kubePlatform) deploymentsPath() string { return k.ns("apps/v1", "deployments") }
func (k *kubePlatform) cronJobsPath() string    { return k.ns("batch/v1", "cronjobs") }
func (k *kubePlatform) jobsPath() string        { return k.ns("batch/v1", "jobs") }
func (k *kubePlatform) podsPath() string        { return k.ns("", "pods") }
func (k *kubePlatform) scaledObjectsPath() string {
	return k.ns("keda.sh/v1alpha1", "scaledobjects")
}

// findRelease makes sure the instance label value is known.
func (k *kubePlatform) findRelease(ctx context.Context) error {
	if k.release != "" {
		return nil
	}
	if k.cfg.Release != "" {
		k.release = k.cfg.Release
		return nil
	}
	if k.cfg.Self == "" {
		return Refusef("the Helm release name is not known: set %s", EnvRelease)
	}
	var me pod
	if err := k.do(ctx, http.MethodGet, k.podsPath()+"/"+url.PathEscape(k.cfg.Self), nil, "", nil, &me); err != nil {
		return Refusef("the Helm release name is not known (%s is not set and the job's own pod cannot be read): %v", EnvRelease, err)
	}
	if me.Metadata.Labels[LabelInstance] == "" {
		return Refusef("the Helm release name is not known: set %s", EnvRelease)
	}
	k.release = me.Metadata.Labels[LabelInstance]
	return nil
}

/* ── probe ─────────────────────────────────────────────────────────────── */

type right struct{ group, resource, subresource, verb string }

func (r right) String() string {
	res := r.resource
	if r.subresource != "" {
		res += "/" + r.subresource
	}
	if r.group != "" {
		res += "." + r.group
	}
	return r.verb + " " + res
}

var kubeRights = []right{
	{"apps", "deployments", "", "get"}, {"apps", "deployments", "", "list"},
	{"apps", "deployments", "scale", "get"}, {"apps", "deployments", "scale", "patch"},
	{"batch", "cronjobs", "", "get"}, {"batch", "cronjobs", "", "list"}, {"batch", "cronjobs", "", "patch"},
	{"batch", "jobs", "", "get"}, {"batch", "jobs", "", "list"}, {"batch", "jobs", "", "delete"},
	{"", "pods", "", "get"}, {"", "pods", "", "list"},
}

var kedaRights = []right{
	{"keda.sh", "scaledobjects", "", "get"}, {"keda.sh", "scaledobjects", "", "list"}, {"keda.sh", "scaledobjects", "", "patch"},
}

func (k *kubePlatform) allowed(ctx context.Context, r right) (bool, error) {
	body := map[string]any{
		"apiVersion": "authorization.k8s.io/v1",
		"kind":       "SelfSubjectAccessReview",
		"spec": map[string]any{"resourceAttributes": map[string]any{
			"namespace": k.cfg.Namespace, "verb": r.verb, "group": r.group, "resource": r.resource, "subresource": r.subresource,
		}},
	}
	var out struct {
		Status struct {
			Allowed bool `json:"allowed"`
		} `json:"status"`
	}
	if err := k.do(ctx, http.MethodPost, "/apis/authorization.k8s.io/v1/selfsubjectaccessreviews", nil, "", body, &out); err != nil {
		return false, err
	}
	return out.Status.Allowed, nil
}

// probe is A1b: a SelfSubjectAccessReview for every verb of the Role, and a
// server-side dry-run patch on one writer and one ScaledObject.
func (k *kubePlatform) probe(ctx context.Context, env Env) error {
	// The first call: can the pod reach the API at all? A network policy that
	// does not let it is the usual cause, and the message names the setting.
	if err := k.do(ctx, http.MethodGet, "/version", nil, "", nil, nil); err != nil {
		return Refusef("the Kubernetes API cannot be reached from this pod (a network policy needs upgrade.kubernetesApi.egress, and the service account token must be mounted): %v", err)
	}
	if err := k.findRelease(ctx); err != nil {
		return err
	}
	keda, err := k.kedaPresent(ctx)
	if err != nil {
		return err
	}
	rights := kubeRights
	if keda {
		rights = append(append([]right{}, kubeRights...), kedaRights...)
	}
	var denied []string
	for _, r := range rights {
		ok, err := k.allowed(ctx, r)
		if err != nil {
			return fmt.Errorf("ask the cluster about %s (is the Kubernetes API reachable from this pod? see upgrade.kubernetesApi.egress): %w", r, err)
		}
		if !ok {
			denied = append(denied, r.String())
		}
	}
	if len(denied) > 0 {
		return Refusef("the service account of the upgrade may not do this in namespace %s: %s", k.cfg.Namespace, strings.Join(denied, "; "))
	}
	dry := url.Values{"dryRun": {"All"}}
	deps, err := k.deployments(ctx)
	if err != nil {
		return err
	}
	probed := false
	var foreign []string
	for _, d := range deps {
		if k.skipDeployment(ctx, d) {
			continue
		}
		if _, known := k.cfg.OpenReplicas[d.Metadata.Name]; !known {
			label := d.Metadata.Labels[LabelChart]
			if label == "" {
				label = d.Spec.Template.Metadata.Labels[LabelChart]
			}
			asked := d.Spec.Replicas == nil || *d.Spec.Replicas > 0
			if label != "" && !ownCharts[chartOf(label)] && asked {
				foreign = append(foreign, d.Metadata.Name+" (chart "+label+")")
			} else if len(k.cfg.OpenReplicas) > 0 {
				env.Log.WarnContext(ctx, "the upgrade will stop a Deployment that this chart does not render: if it is not part of the platform, name it in upgrade.exempt (ELITEA_UPGRADE_EXEMPT)",
					"deployment", d.Metadata.Name, "chart", label, "release", k.release)
			}
		}
		if probed {
			continue
		}
		n := 1
		if d.Spec.Replicas != nil {
			n = *d.Spec.Replicas
		}
		if err := k.do(ctx, http.MethodPatch, k.deploymentsPath()+"/"+url.PathEscape(d.Metadata.Name)+"/scale", dry, mergePatch,
			map[string]any{"spec": map[string]any{"replicas": n}}, nil); err != nil {
			return Refusef("a dry-run scale of Deployment %s failed: %v", d.Metadata.Name, err)
		}
		probed = true
	}
	if len(foreign) > 0 {
		return Refusef("the upgrade would stop %s: it carries the label %s=%s of this release, belongs to a chart that is not one of ours, and "+
			"asks for replicas. If it must keep running, name it in upgrade.exempt (%s). If it writes to the platform's stores, scale it to 0 first",
			strings.Join(foreign, ", "), LabelInstance, k.release, EnvExempt)
	}
	if !probed {
		env.Log.WarnContext(ctx, "no Deployment of the release was found: the fence has nothing to stop", "release", k.release, "namespace", k.cfg.Namespace)
	}
	if keda {
		var sos list[scaledObject]
		if err := k.do(ctx, http.MethodGet, k.scaledObjectsPath(), k.selector(), "", nil, &sos); err != nil {
			return fmt.Errorf("list the ScaledObjects: %w", err)
		}
		for _, so := range sos.Items {
			if k.skip(ctx, so.Metadata) {
				continue
			}
			if err := k.do(ctx, http.MethodPatch, k.scaledObjectsPath()+"/"+url.PathEscape(so.Metadata.Name), dry, mergePatch,
				map[string]any{"metadata": map[string]any{"annotations": map[string]any{AnnotationKedaPause: "0"}}}, nil); err != nil {
				return Refusef("a dry-run pause of ScaledObject %s failed: %v", so.Metadata.Name, err)
			}
			break
		}
	}
	// The last check, and the one that matters most: a pod that counts as a
	// writer and that no stop reaches would hold the proof open for the whole
	// wait, and the job would return to the old version by itself. Refuse now,
	// before anything stops.
	strays, err := k.strays(ctx)
	if err != nil {
		return err
	}
	if len(strays) > 0 {
		return Refusef("%s: the upgrade would stop nothing of it and could never prove that the writers are gone. "+
			"If it is part of the platform, give its Deployment the label %s=%s on the Deployment and on its pods (or "+
			"app.kubernetes.io/instance=%s on its pod template); if it is not, name its Deployment in upgrade.exempt (%s) "+
			"or put %s=%s on its pods",
			describe(strays, 5), LabelInstance, k.release, k.release, EnvExempt, LabelExempt, ExemptValue)
	}
	return nil
}

// kedaPresent says whether the KEDA API exists in this cluster.
func (k *kubePlatform) kedaPresent(ctx context.Context) (bool, error) {
	err := k.do(ctx, http.MethodGet, "/apis/keda.sh/v1alpha1", nil, "", nil, nil)
	switch {
	case err == nil:
		return true, nil
	case isStatus(err, http.StatusNotFound):
		return false, nil
	default:
		return false, fmt.Errorf("look for the KEDA API: %w", err)
	}
}

/* ── list, stop, restore ───────────────────────────────────────────────── */

func (k *kubePlatform) waveOf(m objMeta) Wave { return k.last.wave(m.Name, m.Labels[LabelName]) }

func (k *kubePlatform) list(ctx context.Context) ([]Item, error) {
	if err := k.findRelease(ctx); err != nil {
		return nil, err
	}
	var items []Item
	deps, err := k.deployments(ctx)
	if err != nil {
		return nil, err
	}
	for _, d := range deps {
		if k.skipDeployment(ctx, d) {
			continue
		}
		n := 1
		if d.Spec.Replicas != nil {
			n = *d.Spec.Replicas
		}
		items = append(items, Item{Key: "deployment/" + d.Metadata.Name, Kind: kindDeployment, Name: d.Metadata.Name,
			Wave: k.waveOf(d.Metadata), State: rawState(kubeState{Replicas: &n})})
	}
	var crons list[cronJob]
	if err := k.do(ctx, http.MethodGet, k.cronJobsPath(), k.selector(), "", nil, &crons); err != nil {
		return nil, fmt.Errorf("list the CronJobs: %w", err)
	}
	for _, c := range crons.Items {
		if k.skip(ctx, c.Metadata) {
			continue
		}
		s := c.Spec.Suspend != nil && *c.Spec.Suspend
		items = append(items, Item{Key: "cronjob/" + c.Metadata.Name, Kind: kindCronJob, Name: c.Metadata.Name,
			Wave: WaveOne, State: rawState(kubeState{Suspend: &s})})
	}
	var jobs list[job]
	if err := k.do(ctx, http.MethodGet, k.jobsPath(), k.selector(), "", nil, &jobs); err != nil {
		return nil, fmt.Errorf("list the Jobs: %w", err)
	}
	for _, j := range jobs.Items {
		if k.skip(ctx, j.Metadata) || j.finished() {
			continue
		}
		items = append(items, Item{Key: "job/" + j.Metadata.Name, Kind: kindJob, Name: j.Metadata.Name, Wave: WaveOne})
	}
	keda, err := k.kedaPresent(ctx)
	if err != nil {
		return nil, err
	}
	if keda {
		var sos list[scaledObject]
		if err := k.do(ctx, http.MethodGet, k.scaledObjectsPath(), k.selector(), "", nil, &sos); err != nil {
			return nil, fmt.Errorf("list the ScaledObjects: %w", err)
		}
		for _, so := range sos.Items {
			if k.skip(ctx, so.Metadata) {
				continue
			}
			old, had := so.Metadata.Annotations[AnnotationKedaPause]
			items = append(items, Item{Key: "scaledobject/" + so.Metadata.Name, Kind: kindScaledObject, Name: so.Metadata.Name,
				Wave: WaveOne, State: rawState(kubeState{Had: boolPtr(had), Value: old})})
		}
	}
	return items, nil
}

func (k *kubePlatform) scale(ctx context.Context, name string, n int) error {
	err := k.do(ctx, http.MethodPatch, k.deploymentsPath()+"/"+url.PathEscape(name)+"/scale", nil, mergePatch,
		map[string]any{"spec": map[string]any{"replicas": n}}, nil)
	if isStatus(err, http.StatusNotFound) {
		return nil
	}
	return err
}

func (k *kubePlatform) suspend(ctx context.Context, name string, v bool) error {
	err := k.do(ctx, http.MethodPatch, k.cronJobsPath()+"/"+url.PathEscape(name), nil, mergePatch,
		map[string]any{"spec": map[string]any{"suspend": v}}, nil)
	if isStatus(err, http.StatusNotFound) {
		return nil
	}
	return err
}

// pause sets the KEDA annotation; a nil value removes it.
func (k *kubePlatform) pause(ctx context.Context, name string, value *string) error {
	var v any
	if value != nil {
		v = *value
	}
	err := k.do(ctx, http.MethodPatch, k.scaledObjectsPath()+"/"+url.PathEscape(name), nil, mergePatch,
		map[string]any{"metadata": map[string]any{"annotations": map[string]any{AnnotationKedaPause: v}}}, nil)
	if isStatus(err, http.StatusNotFound) {
		return nil
	}
	return err
}

func (k *kubePlatform) stop(ctx context.Context, it Item) error {
	switch it.Kind {
	case kindDeployment:
		return k.scale(ctx, it.Name, 0)
	case kindCronJob:
		return k.suspend(ctx, it.Name, true)
	case kindJob:
		err := k.do(ctx, http.MethodDelete, k.jobsPath()+"/"+url.PathEscape(it.Name), url.Values{"propagationPolicy": {"Background"}}, "", nil, nil)
		if isStatus(err, http.StatusNotFound) {
			return nil
		}
		return err
	case kindScaledObject:
		zero := "0"
		return k.pause(ctx, it.Name, &zero)
	}
	return fmt.Errorf("unknown kind %q", it.Kind)
}

func (k *kubePlatform) restore(ctx context.Context, it Item) error {
	s := stateOf(it)
	switch it.Kind {
	case kindDeployment:
		if s.Replicas == nil {
			return nil
		}
		return k.scale(ctx, it.Name, *s.Replicas)
	case kindCronJob:
		if s.Suspend == nil {
			return nil
		}
		return k.suspend(ctx, it.Name, *s.Suspend)
	case kindScaledObject:
		if s.Had != nil && *s.Had {
			v := s.Value
			return k.pause(ctx, it.Name, &v)
		}
		return k.pause(ctx, it.Name, nil)
	case kindJob:
		// A Job that was deleted cannot come back. The log says so, once, in Restore.
		return nil
	}
	return fmt.Errorf("unknown kind %q", it.Kind)
}

/* ── alive: the proof ──────────────────────────────────────────────────── */

// alive is everything that is, or can be, a writer: pods (terminating ones
// too), Deployments that ask for replicas, CronJobs that are not suspended,
// Jobs that run, and ScaledObjects that are not paused at zero.
func (k *kubePlatform) alive(ctx context.Context) ([]Alive, error) {
	if err := k.findRelease(ctx); err != nil {
		return nil, err
	}
	var out []Alive
	writers, err := k.writerPods(ctx)
	if err != nil {
		return nil, err
	}
	for _, p := range writers {
		_, ownerName := ownerOf(p)
		what := "pod/" + p.Metadata.Name
		if p.Metadata.DeletionTimestamp != nil {
			what += " (terminating)"
		}
		out = append(out, Alive{What: what, Wave: k.last.wave(p.Metadata.Labels[LabelName], ownerName, trimHash(ownerName))})
	}
	deps, err := k.deployments(ctx)
	if err != nil {
		return nil, err
	}
	for _, d := range deps {
		if k.skipDeployment(ctx, d) {
			continue
		}
		if d.Spec.Replicas == nil || *d.Spec.Replicas > 0 {
			out = append(out, Alive{What: "deployment/" + d.Metadata.Name + " (replicas asked)", Wave: k.waveOf(d.Metadata)})
		}
	}
	var crons list[cronJob]
	if err := k.do(ctx, http.MethodGet, k.cronJobsPath(), k.selector(), "", nil, &crons); err != nil {
		return nil, fmt.Errorf("list the CronJobs: %w", err)
	}
	for _, c := range crons.Items {
		if !k.skip(ctx, c.Metadata) && (c.Spec.Suspend == nil || !*c.Spec.Suspend) {
			out = append(out, Alive{What: "cronjob/" + c.Metadata.Name + " (not suspended)", Wave: WaveOne})
		}
	}
	var jobs list[job]
	if err := k.do(ctx, http.MethodGet, k.jobsPath(), k.selector(), "", nil, &jobs); err != nil {
		return nil, fmt.Errorf("list the Jobs: %w", err)
	}
	for _, j := range jobs.Items {
		if !k.skip(ctx, j.Metadata) && !j.finished() {
			out = append(out, Alive{What: "job/" + j.Metadata.Name, Wave: WaveOne})
		}
	}
	keda, err := k.kedaPresent(ctx)
	if err != nil {
		return nil, err
	}
	if keda {
		var sos list[scaledObject]
		if err := k.do(ctx, http.MethodGet, k.scaledObjectsPath(), k.selector(), "", nil, &sos); err != nil {
			return nil, fmt.Errorf("list the ScaledObjects: %w", err)
		}
		for _, so := range sos.Items {
			if !k.skip(ctx, so.Metadata) && so.Metadata.Annotations[AnnotationKedaPause] != "0" {
				out = append(out, Alive{What: "scaledobject/" + so.Metadata.Name + " (not paused)", Wave: WaveOne})
			}
		}
	}
	return out, nil
}

func ownerOf(p pod) (kind, name string) {
	if len(p.Metadata.OwnerReferences) > 0 {
		return p.Metadata.OwnerReferences[0].Kind, p.Metadata.OwnerReferences[0].Name
	}
	return "", ""
}

// writerPods are the pods of the release that count as writers: not the upgrade's
// own, not finished, not of a StatefulSet or a DaemonSet, not of a workload that
// stays running.
func (k *kubePlatform) writerPods(ctx context.Context) ([]pod, error) {
	var pods list[pod]
	if err := k.do(ctx, http.MethodGet, k.podsPath(), k.selector(), "", nil, &pods); err != nil {
		return nil, fmt.Errorf("list the pods: %w", err)
	}
	var out []pod
	for _, p := range pods.Items {
		if labelExempt(p.Metadata) || p.Metadata.Name == k.cfg.Self {
			continue
		}
		if p.Status.Phase == "Succeeded" || p.Status.Phase == "Failed" {
			continue
		}
		owner, ownerName := ownerOf(p)
		if owner == "StatefulSet" || owner == "DaemonSet" {
			continue
		}
		// A pod of a Deployment that stays running (the operator of KEDA).
		if k.exemptNames[trimHash(ownerName)] || (owner == "Job" && ownerName == k.ownJob(ctx)) {
			continue
		}
		out = append(out, p)
	}
	return out, nil
}

// strays are the writer pods that belong to nothing the fence stops: not to a
// Deployment, a CronJob or a Job that list would answer.
func (k *kubePlatform) strays(ctx context.Context) ([]Alive, error) {
	writers, err := k.writerPods(ctx)
	if err != nil || len(writers) == 0 {
		return nil, err
	}
	deps, err := k.deployments(ctx)
	if err != nil {
		return nil, err
	}
	stopped := map[string]bool{}
	for _, d := range deps {
		if !k.skipDeployment(ctx, d) {
			stopped[d.Metadata.Name] = true
		}
	}
	var crons list[cronJob]
	if err := k.do(ctx, http.MethodGet, k.cronJobsPath(), k.selector(), "", nil, &crons); err != nil {
		return nil, fmt.Errorf("list the CronJobs: %w", err)
	}
	cronNames := map[string]bool{}
	for _, c := range crons.Items {
		if !k.skip(ctx, c.Metadata) {
			cronNames[c.Metadata.Name] = true
		}
	}
	var jobs list[job]
	if err := k.do(ctx, http.MethodGet, k.jobsPath(), k.selector(), "", nil, &jobs); err != nil {
		return nil, fmt.Errorf("list the Jobs: %w", err)
	}
	jobNames := map[string]bool{}
	for _, j := range jobs.Items {
		if !k.skip(ctx, j.Metadata) {
			jobNames[j.Metadata.Name] = true
		}
	}
	var out []Alive
	for _, p := range writers {
		kind, name := ownerOf(p)
		switch {
		case kind == "ReplicaSet" && stopped[trimHash(name)]:
			continue
		case kind == "Job" && (jobNames[name] || cronNames[trimHash(name)]):
			continue
		}
		what := "pod/" + p.Metadata.Name + " belongs to no workload that the upgrade stops"
		if kind != "" {
			what += " (" + kind + " " + name + ")"
		}
		out = append(out, Alive{What: what})
	}
	return out, nil
}

// trimHash takes the pod-template hash off a ReplicaSet name.
func trimHash(name string) string {
	if i := strings.LastIndexByte(name, '-'); i > 0 {
		return name[:i]
	}
	return name
}

/* ── open ──────────────────────────────────────────────────────────────── */

// target is a Deployment that the open step brings up.
type target struct {
	name string
	want int
}

// targets are the Deployments that the open step brings up. What the new
// manifest renders wins. A saved Deployment that the manifest does not name (the
// old name after a fullnameOverride change, a component that was switched off,
// a prune that has not run yet) is NOT a target when the manifest gave counts at
// all: it was not updated, it may still carry the old image, and a server of the
// old version must never start on the converted database. It stays at zero (see
// notRendered). Only when the manifest gave no counts do the saved counts serve.
func (k *kubePlatform) targets(saved []Item) []target {
	named := len(k.cfg.OpenReplicas) > 0
	seen := map[string]bool{}
	var out []target
	for _, it := range saved {
		if it.Kind != kindDeployment {
			continue
		}
		seen[it.Name] = true
		want, ok := k.cfg.OpenReplicas[it.Name]
		if !ok {
			if named {
				continue
			}
			if s := stateOf(it); s.Replicas != nil {
				want = *s.Replicas
			}
		}
		out = append(out, target{it.Name, want})
	}
	for name, n := range k.cfg.OpenReplicas {
		if !seen[name] {
			out = append(out, target{name, n})
		}
	}
	return out
}

// notRendered are the saved Deployments and CronJobs that the new manifest does
// not render, and so stay as the fence left them. Nothing here is a refusal: the
// platform must open.
func (k *kubePlatform) notRendered(saved []Item) (deployments, cronJobs []Item) {
	for _, it := range saved {
		switch it.Kind {
		case kindDeployment:
			if _, ok := k.cfg.OpenReplicas[it.Name]; !ok && len(k.cfg.OpenReplicas) > 0 {
				deployments = append(deployments, it)
			}
		case kindCronJob:
			if k.cfg.OpenCronJobs != nil && !k.cfg.OpenCronJobs[it.Name] {
				cronJobs = append(cronJobs, it)
			}
		}
	}
	return deployments, cronJobs
}

// heldBack decides what the open step leaves alone, and says so: one WARN line
// for each. It returns the keys of the saved items that are not restored: the
// Deployments, the CronJobs, and the ScaledObjects that scale such a Deployment
// (a lifted pause would start the old server through the autoscaler).
func (k *kubePlatform) heldBack(ctx context.Context, env Env, saved []Item) (map[string]bool, error) {
	deps, crons := k.notRendered(saved)
	held := map[string]bool{}
	gone := map[string]bool{}
	for _, it := range deps {
		held[it.Key] = true
		gone[it.Name] = true
		env.Log.WarnContext(ctx, "a Deployment of this release is not in the new manifest: it stays at zero replicas, because it may still be the old version. Delete it (or let the prune remove it); if it belongs to you and not to this chart, scale it up by hand when it is safe",
			"deployment", it.Name)
	}
	for _, it := range crons {
		held[it.Key] = true
		env.Log.WarnContext(ctx, "a CronJob of this release is not in the new manifest: it stays suspended, because it may still be the old version. Delete it (or let the prune remove it); if it belongs to you and not to this chart, unsuspend it by hand when it is safe",
			"cronjob", it.Name)
	}
	if len(gone) == 0 {
		return held, nil
	}
	var sos list[scaledObject]
	if err := k.do(ctx, http.MethodGet, k.scaledObjectsPath(), k.selector(), "", nil, &sos); err != nil {
		if isStatus(err, http.StatusNotFound) {
			return held, nil
		}
		return nil, fmt.Errorf("list the ScaledObjects: %w", err)
	}
	for _, so := range sos.Items {
		target := so.Spec.ScaleTargetRef.Name
		if target == "" {
			target = so.Metadata.Name
		}
		if gone[target] {
			held["scaledobject/"+so.Metadata.Name] = true
			env.Log.WarnContext(ctx, "a ScaledObject scales a Deployment that is not in the new manifest: it stays paused. Delete it together with the Deployment; if they belong to you and not to this chart, remove the pause annotation "+AnnotationKedaPause+" by hand when it is safe",
				"scaledobject", so.Metadata.Name, "deployment", target)
		}
	}
	return held, nil
}

func (k *kubePlatform) open(ctx context.Context, env Env, saved []Item) error {
	if err := k.findRelease(ctx); err != nil {
		return err
	}
	ts := k.targets(saved)
	// Nothing starts before every Deployment that is to start carries the new
	// version: an old server on the converted database is the one thing that
	// must never happen after the swap.
	if err := k.checkVersions(ctx, env, ts); err != nil {
		return err
	}
	if len(k.cfg.OpenReplicas) == 0 {
		env.Log.WarnContext(ctx, "the new manifest gave no replica counts: the writers go back to the counts that were saved", "setting", EnvOpenReplicas)
	}
	held, err := k.heldBack(ctx, env, saved)
	if err != nil {
		return err
	}
	var errs []error
	// The workloads first, then the autoscaler and the schedules. A Deployment
	// that already runs at the count or above it (a start step, or an autoscaler
	// that raised it) is left as it is.
	for _, t := range ts {
		if err := k.raise(ctx, t.name, t.want); err != nil {
			errs = append(errs, fmt.Errorf("scale %s to %d: %w", t.name, t.want, err))
		}
	}
	for _, it := range saved {
		if (it.Kind == kindScaledObject || it.Kind == kindCronJob) && !held[it.Key] {
			if err := k.restore(ctx, it); err != nil {
				errs = append(errs, fmt.Errorf("restore %s: %w", it.Key, err))
			}
		}
	}
	if err := errors.Join(errs...); err != nil {
		return err
	}
	env.Log.InfoContext(ctx, "the writers are scaled to what the new manifest renders", "deployments", len(ts))
	return k.waitReady(ctx, ts)
}

// raise scales a Deployment up to n, and never down: a start step or an
// autoscaler may have set a higher count already. A missing Deployment is not an
// error here (scale ignores it as well).
func (k *kubePlatform) raise(ctx context.Context, name string, n int) error {
	if n > 0 {
		d, found, err := k.readDeployment(ctx, name)
		if err != nil {
			return err
		}
		if !found {
			return nil
		}
		if d.Spec.Replicas != nil && *d.Spec.Replicas >= n {
			return nil
		}
	}
	return k.scale(ctx, name, n)
}

func (k *kubePlatform) ready(ctx context.Context, env Env, saved []Item) error {
	if err := k.findRelease(ctx); err != nil {
		return err
	}
	if err := k.waitReady(ctx, k.targets(saved)); err != nil {
		return err
	}
	if k.cfg.Extra != nil {
		return k.cfg.Extra(ctx, env)
	}
	return nil
}

// waitReady polls until each Deployment with a want above zero has that many
// ready replicas of the current generation, or ctx ends.
func (k *kubePlatform) waitReady(ctx context.Context, ts []target) error {
	var last []string
	for {
		var waiting []string
		for _, t := range ts {
			if t.want == 0 {
				continue
			}
			var d deployment
			err := k.do(ctx, http.MethodGet, k.deploymentsPath()+"/"+url.PathEscape(t.name), nil, "", nil, &d)
			if isStatus(err, http.StatusNotFound) {
				waiting = append(waiting, t.name+" (not found)")
				continue
			}
			if err != nil {
				if ctx.Err() != nil && len(last) > 0 {
					// the time ended inside a call: say what was waited for
					return fmt.Errorf("not ready: %s: %w", strings.Join(last, ", "), ctx.Err())
				}
				return fmt.Errorf("read Deployment %s: %w", t.name, err)
			}
			if d.Status.ObservedGeneration < d.Metadata.Generation || d.Status.ReadyReplicas < t.want || d.Status.UpdatedReplicas < t.want {
				waiting = append(waiting, fmt.Sprintf("%s (%d of %d ready)", t.name, d.Status.ReadyReplicas, t.want))
			}
		}
		if len(waiting) == 0 {
			return nil
		}
		last = waiting
		if err := k.sleep(ctx, k.poll); err != nil {
			return fmt.Errorf("not ready: %s: %w", strings.Join(waiting, ", "), err)
		}
	}
}
