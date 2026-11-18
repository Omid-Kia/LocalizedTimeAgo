{{- define "url-shortener.name" -}}
{{- .Chart.Name | trunc 63 | trimSuffix "-" -}}
{{- end -}}

{{- define "url-shortener.labels" -}}
app.kubernetes.io/name: {{ include "url-shortener.name" . }}
app.kubernetes.io/instance: {{ .Release.Name }}
app.kubernetes.io/version: {{ .Chart.AppVersion | quote }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
helm.sh/chart: {{ printf "%s-%s" .Chart.Name .Chart.Version | replace "+" "_" }}
{{- end -}}

{{- define "url-shortener.selectorLabels" -}}
app.kubernetes.io/name: {{ include "url-shortener.name" . }}
app.kubernetes.io/instance: {{ .Release.Name }}
{{- end -}}

{{- define "url-shortener.componentSelector" -}}
{{ include "url-shortener.selectorLabels" .ctx }}
app.kubernetes.io/component: {{ .component }}
{{- end -}}

{{- define "url-shortener.llmbenchProviders" -}}
{{- $p := .Values.llmbench.providers -}}
{{- if .Values.nineRouter.enabled -}}
{{- $p = printf "%s,9router=http://%s-9router:20128/v1" $p (include "url-shortener.name" .) -}}
{{- end -}}
{{- $p -}}
{{- end -}}

