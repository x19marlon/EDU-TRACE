#!/usr/bin/env bash
set -euo pipefail

COMMIT="${1:-origin/main}"
SERVICIOS="${SERVICIOS:-edutrace-sandbox edutrace-ia edutrace-avisos edutrace-backend edutrace-web}"
REINICIAR="${REINICIAR:-sudo systemctl restart}"
cd "$(dirname "$0")/.."

if [ ! -f .env ]; then
  echo "✗ Falta .env en $(pwd)"
  exit 1
fi
set -a
source .env
set +a
SALUD="${SALUD:-http://127.0.0.1:${PORT:-8080}/api/health}"
WEB_SALUD="${WEB_SALUD:-http://127.0.0.1:${WEB_PORT:-3000}/login}"
ANTERIOR="$(git rev-parse HEAD)"

construir() {
  echo "2. Compilando el backend"
  go build -o bin/edutrace-server ./cmd/server
  go build -o bin/edutrace-respaldo ./cmd/respaldo
  go build -o bin/edutrace-sandbox ./cmd/sandbox
  go build -o bin/edutrace-ia ./cmd/ai_service
  go build -o bin/edutrace-avisos ./cmd/advices
  echo "3. Compilando el frontend"
  (cd web && npm ci --no-audit --no-fund && npm run build)
}

reiniciar() {
  echo "4. Reiniciando $SERVICIOS"
  $REINICIAR $SERVICIOS
  echo "5. Comprobando $SALUD y $WEB_SALUD"
  for _ in $(seq 1 30); do
    salud="$(curl -fsS "$SALUD" 2>/dev/null)" || salud=""
    if grep -q '"sandbox":true' <<< "$salud" && grep -q '"avisos":true' <<< "$salud" && curl -fsS -o /dev/null "$WEB_SALUD" 2>&1; then # el core debe responder y ver al sandbox y a los avisos
      return 0
    fi
    sleep 2
  done
  return 1
}

echo "1. Actualizando el código a $COMMIT (ahora: ${ANTERIOR:0:7})"
git fetch --quiet origin
git checkout --quiet --force "$COMMIT"

if construir && reiniciar; then
  echo " EduTrace $(git rev-parse --short HEAD) desplegado"
  exit 0
fi

echo " El despliegue falló; vuelvo a ${ANTERIOR:0:7}"
git checkout --quiet --force "$ANTERIOR"
if construir && reiniciar; then
  echo " Se restauró ${ANTERIOR:0:7}"
else
  echo "Tampoco arrancó la versión anterior: revisa journalctl -u edutrace-backend -u edutrace-sandbox -u edutrace-ia -u edutrace-avisos -u edutrace-web"
fi
exit 1
