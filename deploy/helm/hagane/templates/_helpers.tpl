{{- define "hagane.fullname" -}}
{{- if contains .Chart.Name .Release.Name -}}{{ .Release.Name | trunc 50 | trimSuffix "-" }}{{- else -}}{{ printf "%s-%s" .Release.Name .Chart.Name | trunc 50 | trimSuffix "-" }}{{- end -}}
{{- end -}}

{{- define "hagane.version" -}}{{ .Values.image.tag | default .Chart.AppVersion }}{{- end -}}

{{- define "hagane.image" -}}{{ .Values.image.repository }}:{{ include "hagane.version" . }}{{- end -}}

{{- define "hagane.serviceAccount" -}}{{ .Values.serviceAccount.name | default (include "hagane.fullname" .) }}{{- end -}}

{{- define "hagane.labels" -}}
app.kubernetes.io/name: {{ .name }}
app.kubernetes.io/instance: {{ .root.Release.Name }}
app.kubernetes.io/part-of: hagane
app.kubernetes.io/version: {{ include "hagane.version" .root | quote }}
app.kubernetes.io/managed-by: {{ .root.Release.Service }}
helm.sh/chart: {{ .root.Chart.Name }}-{{ .root.Chart.Version | replace "+" "_" }}
{{- end -}}

{{- define "hagane.selector" -}}
app.kubernetes.io/name: {{ .name }}
app.kubernetes.io/instance: {{ .root.Release.Name }}
{{- end -}}

{{/* The image's user (distroless nonroot); secrets group-readable through fsGroup. */}}
{{- define "hagane.podSecurity" -}}
securityContext:
  runAsNonRoot: true
  runAsUser: 65532
  runAsGroup: 65532
  fsGroup: 65532
  fsGroupChangePolicy: OnRootMismatch
  seccompProfile: {type: RuntimeDefault}
{{- end -}}

{{- define "hagane.containerSecurity" -}}
securityContext:
  allowPrivilegeEscalation: false
  readOnlyRootFilesystem: true
  capabilities: {drop: [ALL]}
{{- end -}}

{{/* A Secret key as an env var. */}}
{{- define "hagane.secretEnv" -}}
- name: {{ .env }}
  valueFrom:
    secretKeyRef: {name: {{ .secret | quote }}, key: {{ .key | quote }}}
{{- end -}}

{{/* One key of a Secret as a volume: no pod sees the rest (a CA Secret may hold its key too). */}}
{{- define "hagane.secretKeyVolume" -}}
- name: {{ .name }}
  secret:
    secretName: {{ .secret | quote }}
    defaultMode: 0440
    items: [{key: {{ .key | quote }}, path: {{ .key | quote }}}]
{{- end -}}

{{/* The database settings and PostgreSQL CA, for serve and the migrate Job alike. */}}
{{- define "hagane.dbEnv" -}}
{{- $db := .Values.database -}}
{{ include "hagane.secretEnv" (dict "env" "HAGANE_DATABASE_URL" "secret" (required "database.secret is required" $db.secret) "key" $db.appURLKey) }}
{{ include "hagane.secretEnv" (dict "env" "HAGANE_MIGRATE_DATABASE_URL" "secret" $db.secret "key" $db.migrateURLKey) }}
{{- end -}}

{{- define "hagane.checks" -}}
{{- if not .Values.baseURL }}{{ fail "baseURL is required (Hagane's external URL)" }}{{ end -}}
{{- if and (gt (int .Values.replicas) 1) (not .Values.valkey.url) }}{{ fail "replicas > 1 needs valkey.url: the replicas share state in Valkey" }}{{ end -}}
{{- if and (gt (int .Values.replicas) 1) (not .Values.blobs.url) (not .Values.blobs.persistence.existingClaim) }}{{ fail "replicas > 1 needs blobs.url (S3) or a ReadWriteMany blobs.persistence.existingClaim" }}{{ end -}}
{{- if .Values.gitdb.enabled }}
{{- if not .Values.gitdb.addr }}{{ fail "gitdb.enabled needs gitdb.addr" }}{{ end -}}
{{- if not .Values.gitdb.gitURL }}{{ fail "gitdb.enabled needs gitdb.gitURL" }}{{ end -}}
{{- if not .Values.gitdb.forgeSecret.name }}{{ fail "gitdb.enabled needs gitdb.forgeSecret.name" }}{{ end -}}
{{- if not .Values.gitdb.authzTLSSecret }}{{ fail "gitdb.enabled needs gitdb.authzTLSSecret" }}{{ end -}}
{{- end -}}
{{- end -}}

{{/* The migrate Job's environment: both DSNs, and the graph's owner when the graph is on. */}}
{{- define "hagane.migrateEnv" -}}
{{ include "hagane.dbEnv" . }}
{{- if .Values.graph.enabled }}
{{ include "hagane.secretEnv" (dict "env" "HAGANE_GRAPH_MIGRATE_DATABASE_URL" "secret" .Values.database.secret "key" .Values.graph.migrateURLKey) }}
{{- end }}
{{- end -}}

{{- define "hagane.migrateMounts" -}}
- {name: tmp, mountPath: /tmp}
- {name: db, mountPath: /etc/hagane/db, readOnly: true}
{{- if .Values.database.rootCA.secret }}
- {name: pg-ca, mountPath: /etc/hagane/pg-ca, readOnly: true}
{{- end }}
{{- end -}}
