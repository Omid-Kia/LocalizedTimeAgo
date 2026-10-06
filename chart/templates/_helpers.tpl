{{/*
Base name for every resource. Truncated to 63 chars — the Kubernetes limit for
a label value, and these names become label values.
*/}}
{{- define "url-shortener.name" -}}
{{- .Chart.Name | trunc 63 | trimSuffix "-" -}}
{{- end -}}

{{/*
Labels on every object. The app.kubernetes.io/* set is conventional; instance
and chart make `oc get all -l app.kubernetes.io/instance=<release>` show
exactly what this release owns.
*/}}
{{- define "url-shortener.labels" -}}
app.kubernetes.io/name: {{ include "url-shortener.name" . }}
app.kubernetes.io/instance: {{ .Release.Name }}
app.kubernetes.io/version: {{ .Chart.AppVersion | quote }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
helm.sh/chart: {{ printf "%s-%s" .Chart.Name .Chart.Version | replace "+" "_" }}
{{- end -}}

{{/*
Selector labels — the subset that must never change. A Deployment's and
StatefulSet's spec.selector is immutable after creation, so anything volatile
(version, chart) must stay out or the next `helm upgrade` fails with
"field is immutable" and the release has to be deleted to recover.
*/}}
{{- define "url-shortener.selectorLabels" -}}
app.kubernetes.io/name: {{ include "url-shortener.name" . }}
app.kubernetes.io/instance: {{ .Release.Name }}
{{- end -}}

{{/*
Per-component selector, so the three workloads do not select each other's pods.
Call as:
  include "url-shortener.componentSelector" (dict "ctx" . "component" "postgres")
A template takes one argument, so dict carries both the root scope (.ctx, where
.Release and .Chart live) and the parameter.
*/}}
{{- define "url-shortener.componentSelector" -}}
{{ include "url-shortener.selectorLabels" .ctx }}
app.kubernetes.io/component: {{ .component }}
{{- end -}}