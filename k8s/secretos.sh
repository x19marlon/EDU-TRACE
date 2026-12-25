#!/usr/bin/env bash
# Crea o actualiza los Secrets de EduTrace en el cluster actual (kubectl config current-context)
# Las claves viven en un archivo local que NUNCA se sube al repo:
#   k8s/secretos.sh [archivo]     (por defecto ~/.config/edutrace/k8s-secretos.env)
# Si el archivo no existe se crea con claves aleatorias; ninguna clave se imprime.
#
# Variables del archivo:
#   EDUTRACE_DB_PASSWORD, AVISOS_DB_PASSWORD   claves de los usuarios de PostgreSQL
#   SANDBOX_TOKEN, IA_TOKEN, AVISOS_TOKEN      claves internas entre servicios
#   TEACHER_CODE                               codigo para registrarse como docente
#   BACKUP_RECIPIENT                           llave publica age (opcional, cifra los respaldos)
#   ALERTA_URL                                 webhook de alertas de vigilar (opcional)
#   SMTP_HOST, SMTP_USER, SMTP_PASSWORD, SMTP_FROM          correo (opcional)
#   RESPALDO_RCLONE y RCLONE_CONFIG_*                       subida de respaldos (opcional)
#   OBJECTSTORE_ACCESS_KEY_ID, OBJECTSTORE_SECRET_KEY, OBJECTSTORE_REGION  respaldo continuo (produccion)
#   GHCR_USUARIO, GHCR_TOKEN                   lectura de imagenes privadas de ghcr.io (produccion)
set -euo pipefail

ARCHIVO="${1:-$HOME/.config/edutrace/k8s-secretos.env}"
NS=edutrace

clave() { head -c 32 /dev/urandom | base64 | tr -d '/+=' | head -c 40; } # 40 caracteres seguros para URL

if [ ! -f "$ARCHIVO" ]; then # primera vez: claves nuevas
  mkdir -p "$(dirname "$ARCHIVO")"
  umask 077
  cat > "$ARCHIVO" <<EOF
EDUTRACE_DB_PASSWORD=$(clave)
AVISOS_DB_PASSWORD=$(clave)
SANDBOX_TOKEN=$(clave)
IA_TOKEN=$(clave)
AVISOS_TOKEN=$(clave)
TEACHER_CODE=$(clave | head -c 12)
BACKUP_RECIPIENT=
ALERTA_URL=
EOF
  echo "Claves nuevas en $ARCHIVO (solo tu usuario puede leerlo; guarda una copia segura)"
fi
[ "$(stat -c %a "$ARCHIVO")" = 600 ] || chmod 600 "$ARCHIVO" # que nadie mas lo lea

set -a
# shellcheck disable=SC1090
source "$ARCHIVO"
set +a

for v in EDUTRACE_DB_PASSWORD AVISOS_DB_PASSWORD SANDBOX_TOKEN IA_TOKEN AVISOS_TOKEN TEACHER_CODE; do
  [ -n "${!v:-}" ] || { echo "Falta $v en $ARCHIVO" >&2; exit 1; }
done

echo "Cluster: $(kubectl config current-context)"
kubectl get namespace "$NS" >/dev/null 2>&1 || kubectl create namespace "$NS"

# aplica un Secret generado sin pasar las claves por la linea de comandos visible en ps
aplicar() { kubectl apply -n "$NS" -f - >/dev/null; echo "  secret/$1"; }

# usuarios de PostgreSQL con el formato basic-auth que pide CloudNativePG
kubectl create secret generic edutrace-db -n "$NS" --type=kubernetes.io/basic-auth \
  --from-literal=username=edutrace --from-file=password=<(printf %s "$EDUTRACE_DB_PASSWORD") \
  --dry-run=client -o yaml | aplicar edutrace-db
kubectl create secret generic avisos-db -n "$NS" --type=kubernetes.io/basic-auth \
  --from-literal=username=avisos --from-file=password=<(printf %s "$AVISOS_DB_PASSWORD") \
  --dry-run=client -o yaml | aplicar avisos-db

# claves internas y opciones de operacion
opcionales=()
for v in BACKUP_RECIPIENT ALERTA_URL; do
  [ -n "${!v:-}" ] && opcionales+=(--from-file="$v"=<(printf %s "${!v}"))
done
kubectl create secret generic edutrace-tokens -n "$NS" \
  --from-file=SANDBOX_TOKEN=<(printf %s "$SANDBOX_TOKEN") \
  --from-file=IA_TOKEN=<(printf %s "$IA_TOKEN") \
  --from-file=AVISOS_TOKEN=<(printf %s "$AVISOS_TOKEN") \
  --from-file=TEACHER_CODE=<(printf %s "$TEACHER_CODE") \
  "${opcionales[@]}" \
  --dry-run=client -o yaml | aplicar edutrace-tokens

# correo de avisos, solo si esta configurado
if [ -n "${SMTP_HOST:-}" ]; then
  kubectl create secret generic edutrace-smtp -n "$NS" \
    --from-file=SMTP_HOST=<(printf %s "$SMTP_HOST") \
    --from-file=SMTP_USER=<(printf %s "${SMTP_USER:-}") \
    --from-file=SMTP_PASSWORD=<(printf %s "${SMTP_PASSWORD:-}") \
    --from-file=SMTP_FROM=<(printf %s "${SMTP_FROM:-}") \
    --dry-run=client -o yaml | aplicar edutrace-smtp
fi

# subida de respaldos con rclone: RESPALDO_RCLONE y todas las RCLONE_CONFIG_*
if [ -n "${RESPALDO_RCLONE:-}" ]; then
  args=(--from-file=RESPALDO_RCLONE=<(printf %s "$RESPALDO_RCLONE"))
  while IFS= read -r v; do
    args+=(--from-file="$v"=<(printf %s "${!v}"))
  done < <(compgen -v | grep '^RCLONE_CONFIG_' || true)
  kubectl create secret generic edutrace-respaldo-remoto -n "$NS" "${args[@]}" \
    --dry-run=client -o yaml | aplicar edutrace-respaldo-remoto
fi

# respaldo continuo de CloudNativePG a Object Storage (overlay produccion)
if [ -n "${OBJECTSTORE_ACCESS_KEY_ID:-}" ]; then
  kubectl create secret generic edutrace-objectstore -n "$NS" \
    --from-file=ACCESS_KEY_ID=<(printf %s "$OBJECTSTORE_ACCESS_KEY_ID") \
    --from-file=ACCESS_SECRET_KEY=<(printf %s "${OBJECTSTORE_SECRET_KEY:?falta OBJECTSTORE_SECRET_KEY}") \
    --from-file=REGION=<(printf %s "${OBJECTSTORE_REGION:-sa-bogota-1}") \
    --dry-run=client -o yaml | aplicar edutrace-objectstore
fi

# lectura de imagenes privadas de ghcr.io (overlay produccion)
if [ -n "${GHCR_TOKEN:-}" ]; then
  auth=$(printf '%s:%s' "${GHCR_USUARIO:?falta GHCR_USUARIO}" "$GHCR_TOKEN" | base64 -w0)
  printf '{"auths":{"ghcr.io":{"auth":"%s"}}}' "$auth" > "${TMPDIR:-/tmp}/ghcr.$$.json"
  trap 'rm -f "${TMPDIR:-/tmp}/ghcr.$$.json"' EXIT
  kubectl create secret generic ghcr-lectura -n "$NS" --type=kubernetes.io/dockerconfigjson \
    --from-file=.dockerconfigjson="${TMPDIR:-/tmp}/ghcr.$$.json" \
    --dry-run=client -o yaml | aplicar ghcr-lectura
fi

echo "Listo. Los pods leen las claves nuevas al reiniciarse: kubectl -n $NS rollout restart deploy"
