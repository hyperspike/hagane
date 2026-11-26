{{- define "codeboard.name" -}}
{{- default .Chart.Name .Values.nameOverride | trunc 63 | trimSuffix "-" }}
{{- end }}

{{- define "codeboard.fullname" -}}
{{- if .Values.fullnameOverride }}
{{- .Values.fullnameOverride | trunc 63 | trimSuffix "-" }}
{{- else }}
{{- $name := default .Chart.Name .Values.nameOverride }}
{{- if contains $name .Release.Name }}
{{- .Release.Name | trunc 63 | trimSuffix "-" }}
{{- else }}
{{- printf "%s-%s" .Release.Name $name | trunc 63 | trimSuffix "-" }}
{{- end }}
{{- end }}
{{- end }}

{{- define "codeboard.labels" -}}
helm.sh/chart: {{ printf "%s-%s" .Chart.Name .Chart.Version | replace "+" "_" }}
app.kubernetes.io/name: {{ include "codeboard.name" . }}
app.kubernetes.io/instance: {{ .Release.Name }}
app.kubernetes.io/version: {{ .Chart.AppVersion | quote }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
{{- end }}

{{/* selector labels for one component: include "codeboard.selector" (list . "api") */}}
{{- define "codeboard.selector" -}}
{{- $ := index . 0 -}}
app.kubernetes.io/name: {{ include "codeboard.name" $ }}
app.kubernetes.io/instance: {{ $.Release.Name }}
app.kubernetes.io/component: {{ index . 1 }}
{{- end }}

{{- define "codeboard.image" -}}
{{- if .Values.image.digest -}}
{{ .Values.image.repository }}@{{ .Values.image.digest }}
{{- else -}}
{{ .Values.image.repository }}:{{ .Values.image.tag | default .Chart.AppVersion }}
{{- end -}}
{{- end }}

{{- define "codeboard.serviceAccountName" -}}
{{- if .Values.serviceAccount.create -}}
{{ default (include "codeboard.fullname" .) .Values.serviceAccount.name }}
{{- else -}}
{{ default "default" .Values.serviceAccount.name }}
{{- end -}}
{{- end }}

{{- define "codeboard.dbSecret" -}}
{{- required "database.existingSecret is required: create a Secret with the database URLs first (see README)" .Values.database.existingSecret -}}
{{- end }}

{{- define "codeboard.workerEnabled" -}}
{{- if and .Values.worker.enabled .Values.embeddings.ollamaURL }}true{{ end -}}
{{- end }}

{{/* Environment shared by every long-running component. */}}
{{- define "codeboard.commonEnv" -}}
- name: CODEBOARD_METRICS_LISTEN
  value: ":9090"
- name: OTEL_SERVICE_NAME
  value: {{ printf "codeboard-%s" .component | quote }}
{{- with .root.Values.tracing }}
{{- if .otlpEndpoint }}
- name: OTEL_EXPORTER_OTLP_ENDPOINT
  value: {{ .otlpEndpoint | quote }}
- name: OTEL_TRACES_SAMPLER
  value: {{ .sampler | quote }}
- name: OTEL_TRACES_SAMPLER_ARG
  value: {{ .samplerArg | quote }}
{{- end }}
{{- end }}
- name: OTEL_RESOURCE_ATTRIBUTES
  value: {{ printf "k8s.namespace.name=%s,service.instance.id=$(POD_NAME)" .root.Release.Namespace | quote }}
- name: POD_NAME
  valueFrom:
    fieldRef:
      fieldPath: metadata.name
- name: CODEBOARD_WORKER_NAME
  value: "$(POD_NAME)"
{{- end }}

{{- define "codeboard.embeddingEnv" -}}
{{- with .Values.embeddings }}
- name: CODEBOARD_OLLAMA_URL
  value: {{ .ollamaURL | quote }}
- name: CODEBOARD_EMBEDDING_MODEL
  value: {{ .model | quote }}
{{- if .dimensions }}
- name: CODEBOARD_EMBEDDING_DIMENSIONS
  value: {{ .dimensions | quote }}
{{- end }}
{{- end }}
{{- end }}

{{- define "codeboard.podSecurity" -}}
securityContext:
  {{- toYaml .Values.podSecurityContext | nindent 2 }}
automountServiceAccountToken: false
serviceAccountName: {{ include "codeboard.serviceAccountName" . }}
{{- with .Values.imagePullSecrets }}
imagePullSecrets:
  {{- toYaml . | nindent 2 }}
{{- end }}
{{- end }}

{{/* Git mirror settings; credential files come from mirror.existingSecret. */}}
{{- define "codeboard.mirrorEnv" -}}
- name: CODEBOARD_MIRROR_REMOTE
  value: {{ .Values.mirror.remote | quote }}
- name: CODEBOARD_MIRROR_BRANCH
  value: {{ .Values.mirror.branch | quote }}
- name: CODEBOARD_MIRROR_CACHE_DIR
  value: /tmp/mirror
{{- if hasPrefix "ssh://" .Values.mirror.remote }}
- name: CODEBOARD_MIRROR_SSH_KEY_FILE
  value: /etc/codeboard/mirror/ssh-privatekey
- name: CODEBOARD_MIRROR_SSH_KNOWN_HOSTS_FILE
  value: /etc/codeboard/mirror/known_hosts
{{- else }}
- name: CODEBOARD_MIRROR_TOKEN_FILE
  value: /etc/codeboard/mirror/token
- name: CODEBOARD_MIRROR_TOKEN_USER
  value: {{ .Values.mirror.tokenUser | quote }}
{{- if .Values.mirror.customCA }}
- name: CODEBOARD_MIRROR_CA_FILE
  value: /etc/codeboard/mirror/ca.crt
{{- end }}
{{- end }}
{{- with .Values.mirror.emailDomain }}
- name: CODEBOARD_MIRROR_EMAIL_DOMAIN
  value: {{ . | quote }}
{{- end }}
{{- end }}
