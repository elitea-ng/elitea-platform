{{/*
  The monitoring switch (ADR-0058 E8.14).

  monitoring.enabled (default true) turns every PodMonitor of this chart on
  or off at once. A component's own <component>.metrics.podMonitor.enabled
  wins over it in both directions when it is set (true or false); null or
  absent follows the switch. Either way a PodMonitor renders only where the
  Prometheus Operator's monitoring.coreos.com/v1 API is served.

  monitoring.scraper (a list of NetworkPolicyPeer entries: the Prometheus
  pods) is appended to the peers of every metrics-port NetworkPolicy rule,
  after the component's own list (networkPolicies.metricsFrom,
  networkPolicies.main.metricsFrom, nats.networkPolicy.metricsFrom,
  egressProxy.networkPolicy.adminFrom), which keeps working as before.
*/}}

{{/*
  elitea.monitoring.on: "true" when a component's PodMonitor renders.
  Takes (dict "ctx" $ "pm" <the component's podMonitor block, or nil>).
*/}}
{{- define "elitea.monitoring.on" -}}
{{- $pm := .pm | default dict -}}
{{- $on := eq (include "elitea.monitoring.switch" .ctx) "true" -}}
{{- if and (hasKey $pm "enabled") (not (kindIs "invalid" $pm.enabled)) -}}
{{- $on = $pm.enabled -}}
{{- end -}}
{{- if and $on (.ctx.Capabilities.APIVersions.Has "monitoring.coreos.com/v1") -}}true{{- end -}}
{{- end }}

{{/*
  elitea.monitoring.switch: monitoring.enabled, "true" when unset or null.
  Written with hasKey because `default` would turn an explicit false into
  the default.
*/}}
{{- define "elitea.monitoring.switch" -}}
{{- $mon := .Values.monitoring | default dict -}}
{{- if and (hasKey $mon "enabled") (not (kindIs "invalid" $mon.enabled)) -}}
{{- if $mon.enabled -}}true{{- end -}}
{{- else -}}
true
{{- end -}}
{{- end }}

{{/*
  elitea.monitoring.peers: the peers of a metrics-port rule as a JSON list,
  the component's own peers first and monitoring.scraper after them. Read
  it with fromJsonArray. Takes (dict "ctx" $ "from" <list>).
*/}}
{{- define "elitea.monitoring.peers" -}}
{{- concat (.from | default list) ((.ctx.Values.monitoring | default dict).scraper | default list) | toJson -}}
{{- end }}

{{/*
  elitea.monitoring.guard: refuses a render in which the switch is on, the
  NetworkPolicies are on, the Operator is served and at least one PodMonitor
  of this chart renders, but no scraper is named. Every metrics port would
  then refuse the Prometheus pods, and each PodMonitor would be a target that
  is always down. A scraper is named by monitoring.scraper, or by a list that
  admitted the scraper before the switch existed: networkPolicies.metricsFrom,
  networkPolicies.main.metricsFrom, or egressProxy.networkPolicy.adminFrom
  while the proxy runs. nats.networkPolicy.metricsFrom does not count: its
  default admits every namespace, so it would hide the missing scraper of
  every other component.
*/}}
{{- define "elitea.monitoring.guard" -}}
{{- $v := .Values -}}
{{- $mon := $v.monitoring | default dict -}}
{{- $np := $v.networkPolicies | default dict -}}
{{- $named := or $mon.scraper $np.metricsFrom (dig "main" "metricsFrom" list $np) (and (dig "enabled" false ((index $v "egressProxy") | default dict)) (dig "networkPolicy" "adminFrom" list ((index $v "egressProxy") | default dict))) -}}
{{- if and (eq (include "elitea.monitoring.switch" .) "true") $np.enabled (.Capabilities.APIVersions.Has "monitoring.coreos.com/v1") (not $named) (include "elitea.monitoring.anyPodMonitor" .) -}}
{{- fail "monitoring.enabled is true, networkPolicies.enabled is true and the Prometheus Operator API (monitoring.coreos.com/v1) is served, but no scraper is named: every metrics port would refuse Prometheus. Set monitoring.scraper to the NetworkPolicyPeer entries of your Prometheus pods (for example a namespaceSelector and a podSelector), or set monitoring.enabled=false." -}}
{{- end -}}
{{- end }}

{{/*
  elitea.monitoring.anyPodMonitor: "true" when the switch (or an override)
  turns on the PodMonitor of at least one component that runs. A values file
  that turned every PodMonitor off scrapes in its own way, and the guard
  leaves it alone.
*/}}
{{- define "elitea.monitoring.anyPodMonitor" -}}
{{- $v := .Values -}}
{{- $pms := list -}}
{{- if dig "enabled" false ((index $v "main") | default dict) -}}
{{- $pms = append $pms (dig "safetyAlerts" "podMonitor" dict ((index $v "main") | default dict)) -}}
{{- $pms = append $pms (dig "auditExport" "metrics" "podMonitor" dict ((index $v "main") | default dict)) -}}
{{- end -}}
{{- range $c := list "scheduler" "llmGateway" "deepwiki" "inventory" "vector" "egressProxy" -}}
{{- if dig "enabled" false ((index $v $c) | default dict) -}}
{{- $pms = append $pms (dig "metrics" "podMonitor" dict ((index $v $c) | default dict)) -}}
{{- end -}}
{{- end -}}
{{- if and (dig "enabled" false ((index $v "worker") | default dict)) (dig "metrics" "enabled" false ((index $v "worker") | default dict)) -}}
{{- $pms = append $pms (dig "metrics" "podMonitor" dict ((index $v "worker") | default dict)) -}}
{{- end -}}
{{- if and (dig "enabled" false ((index $v "sandboxKubernetes") | default dict)) (dig "supervisor" "enabled" false ((index $v "sandboxKubernetes") | default dict)) -}}
{{- $pms = append $pms (dig "supervisor" "metrics" "podMonitor" dict ((index $v "sandboxKubernetes") | default dict)) -}}
{{- end -}}
{{- if and (dig "enabled" false ((index $v "nats") | default dict)) (dig "promExporter" "enabled" false ((index $v "nats") | default dict)) -}}
{{- $pms = append $pms (dig "metrics" "podMonitor" dict ((index $v "nats") | default dict)) -}}
{{- end -}}
{{- $any := false -}}
{{- range $pm := $pms -}}
{{- if include "elitea.monitoring.on" (dict "ctx" $ "pm" $pm) -}}{{- $any = true -}}{{- end -}}
{{- end -}}
{{- if $any -}}true{{- end -}}
{{- end }}
