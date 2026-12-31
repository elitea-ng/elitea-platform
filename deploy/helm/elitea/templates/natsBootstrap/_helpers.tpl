{{/*
The bootstrap Job's names. Release-INDEPENDENT, like every other component
here: the pod label nats-bootstrap is what nats.networkPolicy.clients admits
to 4222, and elitea-nats-bootstrap is the name the separate nats-bootstrap
chart used (installed as release `elitea-nats-bootstrap`), so the certificate
Secrets keep their names across the move into this chart.
*/}}
{{- define "nats-bootstrap.name" -}}
nats-bootstrap
{{- end }}

{{- define "nats-bootstrap.fullname" -}}
elitea-nats-bootstrap
{{- end }}

{{- define "nats-bootstrap.labels" -}}
helm.sh/chart: {{ include "nats-bootstrap.name" . }}-{{ .Chart.Version }}
app.kubernetes.io/name: {{ include "nats-bootstrap.name" . }}
app.kubernetes.io/instance: {{ .Release.Name }}
app.kubernetes.io/version: {{ .Chart.AppVersion | quote }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
{{- end }}

{{/*
nats-bootstrap.issuerLabels — the labels of the issuer's ServiceAccount, Role
and RoleBinding (issuer.yaml). No pod carries them: the issuer is the bootstrap
Job's init container (job.yaml).
*/}}
{{- define "nats-bootstrap.issuerLabels" -}}
helm.sh/chart: {{ include "nats-bootstrap.name" . }}-{{ .Chart.Version }}
app.kubernetes.io/name: nats-bootstrap-issuer
app.kubernetes.io/instance: {{ .Release.Name }}
app.kubernetes.io/version: {{ .Chart.AppVersion | quote }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
{{- end }}

{{/*
nats-bootstrap.certificateName — one account's bootstrap Certificate. Called
as (dict "account" <account> "ctx" $).
*/}}
{{- define "nats-bootstrap.certificateName" -}}
{{- printf "%s-%s-nats-client" (include "nats-bootstrap.fullname" .ctx) .account -}}
{{- end }}

{{/*
nats-bootstrap.certificate — the account's bootstrap identity (#1076): a client
certificate from the NATS CA whose URI SAN the server maps to the one user in
that account that may create streams and consumers. Called as
(dict "account" <account> "ctx" $).

The chart does not apply it. It is rendered as JSON into the bootstrap
ConfigMap, and the Job's init container creates it, owned by the Job.
files/nats-bootstrap-issue.sh says why: Argo CD failed the sync on a hook
Certificate that was briefly Ready=False while cert-manager issued it. It
lives as long as the Job, and the certificate itself one hour
(natsBootstrap.tls.certificate.duration).
*/}}
{{- define "nats-bootstrap.certificate" -}}
{{- $ := .ctx -}}
apiVersion: cert-manager.io/v1
kind: Certificate
metadata:
  name: {{ include "nats-bootstrap.certificateName" . }}
  # Not nats-bootstrap.labels: app.kubernetes.io/instance is the label Argo
  # CD's label tracking reads, and an object it tracks but did not render is
  # one it reports OutOfSync and may prune in the middle of the run. Neither
  # Helm nor Argo CD manages it; the Job does.
  labels:
    app.kubernetes.io/name: nats-bootstrap
    app.kubernetes.io/component: bootstrap-identity
    app.kubernetes.io/managed-by: {{ include "nats-bootstrap.fullname" $ }}
spec:
  secretName: {{ include "nats-bootstrap.secretName" . }}
  duration: {{ $.Values.natsBootstrap.tls.certificate.duration }}
  renewBefore: {{ $.Values.natsBootstrap.tls.certificate.renewBefore }}
  isCA: false
  usages:
    - client auth
  commonName: elitea-nats-bootstrap-{{ .account }}
  uris:
    - spiffe://{{ include "nats-bootstrap.trustDomain" $ }}/nats/elitea-nats-bootstrap-{{ .account }}
  privateKey:
    algorithm: ECDSA
    size: 256
  issuerRef:
    {{- include "nats-bootstrap.issuerRef" $ | nindent 4 }}
{{- end }}

{{/*
nats-bootstrap.natsUrl — natsBootstrap.natsUrl, or the URL every component
dials (natsClient), so the Job and the services cannot name different servers.
*/}}
{{- define "nats-bootstrap.natsUrl" -}}
{{- .Values.natsBootstrap.natsUrl | default (include "elitea.natsUrl" .) -}}
{{- end }}

{{/*
nats-bootstrap.issuerRef — the issuer of the bootstrap identities:
natsBootstrap.tls.certificate.issuerRef, or the one natsClient's
certificates come from.
*/}}
{{- define "nats-bootstrap.issuerRef" -}}
{{- $own := .Values.natsBootstrap.tls.certificate.issuerRef | default dict -}}
{{- $client := .Values.natsClient.tls.issuerRef | default dict -}}
name: {{ $own.name | default $client.name | required "natsBootstrap.tls.certificate.issuerRef.name (or natsClient.tls.issuerRef.name) names the NATS CA issuer" }}
kind: {{ $own.kind | default $client.kind | default "Issuer" }}
group: cert-manager.io
{{- end }}

{{- define "nats-bootstrap.trustDomain" -}}
{{- .Values.natsBootstrap.tls.certificate.trustDomain | default .Values.natsClient.tls.trustDomain -}}
{{- end }}

{{/*
nats-bootstrap.secretName — the Secret holding one account's bootstrap
certificate: natsBootstrap.tls.secretNames.<account>, or the one the Job's
own Certificate (nats-bootstrap.certificate) writes.
*/}}
{{- define "nats-bootstrap.secretName" -}}
{{- $names := .ctx.Values.natsBootstrap.tls.secretNames | default dict -}}
{{- get $names .account | default (printf "%s-%s-nats-client-tls" (include "nats-bootstrap.fullname" .ctx) .account) -}}
{{- end }}

{{/*
nats-bootstrap.int renders one numeric value as a quoted integer, or FAILS the
render. Called as (list "path.in.values" .Values.path.in.values).

`int64` alone turns anything it cannot parse ("40k", "1GiB", a typo) into 0,
and natscli reads 0 as "server default": MaxAckPending back at 1000, MaxBytes
and MaxMsgs unbounded. A YAML integer of 7+ digits arrives as a float64
(1.073741824e+09), and `quote` alone renders it in scientific notation, which
natscli refuses. So accept an integer string, an int, or a WHOLE-number float,
and refuse everything else, naming the value.
*/}}
{{- define "nats-bootstrap.int" -}}
{{- $name := index . 0 -}}
{{- $v := index . 1 -}}
{{- $s := toString $v -}}
{{- if kindIs "float64" $v -}}
{{- $s = printf "%.0f" $v -}}
{{- if ne (float64 $s) $v -}}
{{- fail (printf "natsBootstrap.%s must be a whole number, and it is %v" $name $v) -}}
{{- end -}}
{{- end -}}
{{- if not (regexMatch "^-?[0-9]+$" $s) -}}
{{- fail (printf "natsBootstrap.%s must be an integer (no unit suffix), and it is %q" $name $s) -}}
{{- end -}}
{{- $s | quote -}}
{{- end -}}

{{/*
nats-bootstrap.quantity turns a byte quantity into a plain integer string, or
FAILS the render naming the value. Called as (list "path.in.values" $v). It
accepts a whole number (an int, a whole float, or an integer string), or an
integer with one binary unit KiB, MiB, GiB or TiB, or a Kubernetes binary or
decimal suffix (Ki Mi Gi Ti K M G T). The values are quantities of bytes that
natscli takes as plain integers, so the unit is resolved here.
*/}}
{{- define "nats-bootstrap.quantity" -}}
{{- $name := index . 0 -}}
{{- $v := index . 1 -}}
{{- $units := dict "KiB" 1024 "MiB" 1048576 "GiB" 1073741824 "TiB" 1099511627776 "Ki" 1024 "Mi" 1048576 "Gi" 1073741824 "Ti" 1099511627776 "K" 1000 "M" 1000000 "G" 1000000000 "T" 1000000000000 -}}
{{- $text := "" -}}
{{- if kindIs "float64" $v -}}
{{- $text = printf "%.0f" $v -}}
{{- if ne (float64 $text) $v -}}
{{- fail (printf "natsBootstrap.%s must be a whole number of bytes, and it is %v" $name $v) -}}
{{- end -}}
{{- else -}}
{{- $text = toString $v -}}
{{- end -}}
{{- if regexMatch "^[1-9][0-9]*$" $text -}}
{{- $text -}}
{{- else if regexMatch "^[1-9][0-9]*(KiB|MiB|GiB|TiB|Ki|Mi|Gi|Ti|K|M|G|T)$" $text -}}
{{- $unit := regexFind "[A-Za-z]+$" $text -}}
{{- $count := trimSuffix $unit $text | int64 -}}
{{- mul $count (get $units $unit | int64) -}}
{{- else -}}
{{- fail (printf "natsBootstrap.%s must be a number of bytes or a number with KiB, MiB, GiB or TiB (\"64MiB\"), and it is %q" $name $text) -}}
{{- end -}}
{{- end -}}

{{/*
nats-bootstrap.capacity reads a storage size the way Kubernetes writes one
(a plain number, a number with a fraction, or a number with Ki Mi Gi Ti Pi Ei
or k K M G T P E) and answers its bytes, or "" for a form it cannot read. It
never fails the render: the file-store comparison is skipped for a form it
cannot read, and the chart's own settings fail on their own rules.
*/}}
{{- define "nats-bootstrap.capacity" -}}
{{- $v := . -}}
{{- $text := "" -}}
{{- if kindIs "float64" $v -}}
{{- $text = printf "%.0f" $v -}}
{{- else -}}
{{- $text = toString $v -}}
{{- end -}}
{{- $units := dict "Ki" 1024.0 "Mi" 1048576.0 "Gi" 1073741824.0 "Ti" 1099511627776.0 "Pi" 1125899906842624.0 "Ei" 1152921504606846976.0 "k" 1000.0 "K" 1000.0 "M" 1000000.0 "G" 1000000000.0 "T" 1000000000000.0 "P" 1000000000000000.0 "E" 1000000000000000000.0 -}}
{{- if regexMatch "^[0-9]+(\\.[0-9]+)?$" $text -}}
{{- printf "%.0f" (float64 $text) -}}
{{- else if regexMatch "^[0-9]+(\\.[0-9]+)?(Ki|Mi|Gi|Ti|Pi|Ei|k|K|M|G|T|P|E)$" $text -}}
{{- $unit := regexFind "[A-Za-z]+$" $text -}}
{{- $number := float64 (trimSuffix $unit $text) -}}
{{- printf "%.0f" (mulf $number (get $units $unit)) -}}
{{- end -}}
{{- end -}}

{{/*
nats-bootstrap.bytes is nats-bootstrap.quantity, quoted for an env value and
held to the range of a command stream's MaxBytes: 1 MiB to 1 TiB (the
script and elitea-main accept the same range).
*/}}
{{- define "nats-bootstrap.bytes" -}}
{{- $name := index . 0 -}}
{{- $n := include "nats-bootstrap.quantity" . | int64 -}}
{{- if or (lt $n 1048576) (gt $n 1099511627776) -}}
{{- fail (printf "natsBootstrap.%s is %d bytes: a command stream's byte limit is 1 MiB to 1 TiB" $name $n) -}}
{{- end -}}
{{- $n | toString | quote -}}
{{- end -}}

{{/*
elitea.securitySignalStreamMaxAge is the effective max_age of the gateway's
security-signal stream GATEWAY_SECURITY_SIGNALS, and so the reconcile window
of ADR-0058 section 4 (#2343): min(7 days, natsBootstrap.securitySignals.
retentionDays). The bootstrap Job has no database access, so the operator
states the shortest of the guardrail verdict and request-log retention classes
in that value; empty means "not shorter than 7 days". ONE source for three
readers: the bootstrap (NATS_SIGNALS_MAX_AGE) and elitea-main
(ELITEA_SECURITY_SIGNAL_STREAM_MAX_AGE, read by the signal drain's age check
(#2349), the reconcile routine and the retention-write check). Rendered in hours, a duration both nats CLI and Go
parse. A value that is not a whole number of days of at least 1 fails the
render.
*/}}
{{- define "elitea.securitySignalStreamMaxAge" -}}
{{- $d := ((.Values.natsBootstrap.securitySignals | default dict).retentionDays) -}}
{{- $days := 7 -}}
{{- if not (or (kindIs "invalid" $d) (eq (toString $d) "")) -}}
{{- $s := toString $d -}}
{{- if kindIs "float64" $d }}{{ $s = printf "%.0f" $d }}{{ if ne (float64 $s) $d }}{{ $s = "x" }}{{ end }}{{ end -}}
{{- if or (not (regexMatch "^[0-9]+$" $s)) (lt (int64 $s) 1) -}}
{{- fail (printf "natsBootstrap.securitySignals.retentionDays must be a whole number of days, at least 1, or empty (7 days), and it is %v. It states the shortest of the gateway_request_log and guardrail verdict retention, which clamps the security-signal stream's max_age (ADR-0058 section 4)." $d) -}}
{{- end -}}
{{- $days = min 7 (int64 $s) -}}
{{- end -}}
{{- printf "%dh" (mul $days 24) -}}
{{- end }}

{{/*
elitea.securitySignalVolumeStreamMaxAge is the max_age of the gateway's volume
signal stream GATEWAY_SECURITY_SIGNALS_VOLUME (ADR-0058 E1.20a, #2569):
natsBootstrap.securitySignalsVolume.maxAge, whole hours ("24h"). It has no
reconcile clamp of its own, but it must not exceed the content stream's
max_age (elitea.securitySignalStreamMaxAge): elitea-main refuses a signed
signal older than that one window plus the skew on both streams, so a longer
volume window would keep messages elitea-main then terminates as expired. A
value that is not whole hours of at least 1h, or that is larger than the
content stream's max_age, fails the render, naming both.
*/}}
{{- define "elitea.securitySignalVolumeStreamMaxAge" -}}
{{- $v := toString (((.Values.natsBootstrap.securitySignalsVolume | default dict).maxAge) | default "24h") -}}
{{- if not (regexMatch "^[0-9]+h$" $v) -}}
{{- fail (printf "natsBootstrap.securitySignalsVolume.maxAge must be whole hours such as \"24h\", and it is %q (ADR-0058 E1.20a)." $v) -}}
{{- end -}}
{{- $hours := int64 (trimSuffix "h" $v) -}}
{{- $content := int64 (trimSuffix "h" (include "elitea.securitySignalStreamMaxAge" .)) -}}
{{- if lt $hours 1 -}}
{{- fail (printf "natsBootstrap.securitySignalsVolume.maxAge must be at least 1h, and it is %q (ADR-0058 E1.20a)." $v) -}}
{{- end -}}
{{- if gt $hours $content -}}
{{- fail (printf "natsBootstrap.securitySignalsVolume.maxAge (%s) must not exceed the content security-signal stream's max_age (%dh, min(7 days, natsBootstrap.securitySignals.retentionDays)): elitea-main checks the age of a signed signal on both streams against that one window (ADR-0058 E1.20a)." $v $content) -}}
{{- end -}}
{{- printf "%dh" $hours -}}
{{- end }}
