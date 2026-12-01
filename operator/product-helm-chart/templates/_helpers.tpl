{{- define "product.name" -}}
{{- printf "%s-%s" (.Release.Name | trunc 40 | trimSuffix "-") (printf "%s/%s" .Release.Namespace .Release.Name | sha256sum | trunc 12) -}}
{{- end -}}

{{- define "product.image" -}}
{{- $repo := required (printf "%s.repository is required" .prefix) .image.repository -}}
{{- $digest := required (printf "%s.digest is required; use an approved immutable image" .prefix) .image.digest -}}
{{- if not (regexMatch "^sha256:[a-f0-9]{64}$" $digest) -}}
{{- fail (printf "%s.digest must be a sha256 digest" .prefix) -}}
{{- end -}}
{{- printf "%s@%s" $repo $digest -}}
{{- end -}}
