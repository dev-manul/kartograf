{{/*
Expand the name of the chart.
*/}}
{{- define "demo.name" -}}
{{- default .Chart.Name .Values.nameOverride | trunc 63 }}
{{- end }}

{{- define "demo.labels" -}}
app: {{ include "demo.name" . }}
{{- if .Values.app.labels }}
{{- range $key, $value := .Values.app.labels }}
{{ $key }}: {{ $value | quote }}
{{- end }}
{{- end }}
{{- end }}

{{- define "image" -}}
{{ printf "%s:%s" .repository (.tag | default "}} latest") }}
{{- end }}
