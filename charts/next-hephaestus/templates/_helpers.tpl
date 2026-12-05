{{/* Labels every chart-owned metadata object carries. Selectors and pod
templates keep only app.kubernetes.io/name so tenant NetworkPolicies, the git
service pointers and workload affinity keep matching. */}}
{{- define "next-hephaestus.labels" -}}
app.kubernetes.io/part-of: next-hephaestus
app.kubernetes.io/name: next-hephaestus
app.kubernetes.io/instance: {{ .Release.Name }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
helm.sh/chart: next-hephaestus-{{ .Chart.Version | replace "+" "_" }}
{{- end -}}

{{/* Server image coordinate. HEPH_SERVER_IMAGE derives from the same value. */}}
{{- define "next-hephaestus.serverImage" -}}
{{- printf "%s:%s" .Values.image.repository (.Values.image.tag | default .Chart.AppVersion) -}}
{{- end -}}

{{/* Server configuration rendered into the ConfigMap: the user's `config`
map with the chart-derived keys merged over it. The derived dict owns only the
keys it sets; all other keys under the same top-level maps are kept. With
gitea.enabled=false the auth, directory and git maps stand exactly as written. */}}
{{- define "next-hephaestus.fullConfig" -}}
{{- $scheme := .Values.publicScheme -}}
{{- $web := dict "public_url" (printf "%s://%s" $scheme .Values.domain) -}}
{{- if .Values.appsDomain -}}
{{- $_ := set $web "proxy_wildcard_domain" .Values.appsDomain -}}
{{- end -}}
{{- $derived := dict "web" $web -}}
{{- if .Values.gitea.enabled -}}
{{- $giteaOrigin := printf "%s://%s" $scheme .Values.gitea.host -}}
{{- $git := dict
      "internal_clone_url" (printf "http://gitea.%s.svc.cluster.local:3000" .Release.Namespace)
      "service_namespace" .Release.Namespace
      "service_pod_labels" (dict "app.kubernetes.io/name" "gitea")
      "service_port" 3000
      "allowed_hosts" (prepend .Values.gitAllowedHosts .Values.gitea.host) -}}
{{- $_ := set $derived "auth" (dict
      "issuer_url" $giteaOrigin
      "client_id" "next-hephaestus-cli"
      "audience" "next-hephaestus-cli"
      "username_claim" "preferred_username"
      "groups_claim" "groups") -}}
{{- $_ := set $derived "directory" (dict "gitea" (dict "url" (printf "http://gitea.%s.svc.cluster.local:3000" .Release.Namespace) "public_url" $giteaOrigin)) -}}
{{- $_ := set $derived "git" $git -}}
{{- end -}}
{{- $storage := dict "driver" .Values.storage.driver -}}
{{- if eq .Values.storage.driver "sqlite" -}}
{{- $_ := set $storage "dsn" "/var/lib/hephaestus/hephaestus.db" -}}
{{- end -}}
{{- $_ := set $derived "storage" $storage -}}
{{- mergeOverwrite (deepCopy (.Values.config | default dict)) $derived | toYaml -}}
{{- end -}}
