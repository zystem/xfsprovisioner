{{- define "xfsp.name" -}}{{ default .Chart.Name .Values.nameOverride }}{{- end -}}
{{- define "xfsp.tag" -}}{{ default .Chart.AppVersion .Values.image.tag }}{{- end -}}
{{- define "xfsp.labels" -}}
app.kubernetes.io/name: {{ include "xfsp.name" . }}
app.kubernetes.io/instance: {{ .Release.Name }}
app.kubernetes.io/version: {{ .Chart.AppVersion | quote }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
helm.sh/chart: {{ printf "%s-%s" .Chart.Name .Chart.Version }}
{{- end -}}
{{- define "xfsp.selector" -}}
app.kubernetes.io/name: {{ include "xfsp.name" . }}
app.kubernetes.io/instance: {{ .Release.Name }}
{{- end -}}
{{- define "xfsp.checkBase" -}}
{{- $b := .Values.storageClass.parameters.basePath -}}
{{- $h := .Values.agent.hostPath -}}
{{- if not (hasPrefix (printf "%s/" (trimSuffix "/" $h)) (printf "%s/" $b)) -}}
{{- fail (printf "storageClass.parameters.basePath %q must be inside agent.hostPath %q" $b $h) -}}
{{- end -}}
{{- end -}}

{{- define "xfsp.metricsTLSArgs" -}}
{{- if .Values.metrics.tls.secretName }}
- --metrics-tls-cert=/etc/xfsprovisioner/metrics-tls/tls.crt
- --metrics-tls-key=/etc/xfsprovisioner/metrics-tls/tls.key
{{- end }}
{{- end -}}
{{- define "xfsp.metricsScheme" -}}{{ if .Values.metrics.tls.secretName }}HTTPS{{ else }}HTTP{{ end }}{{- end -}}
