#!/usr/bin/env bash
# restaura un respaldo en las bases PostgreSQL de DATABASE_URL y AVISOS_DATABASE_URL.
# antes saca un respaldo de seguridad del estado actual; si la app no arranca, vuelve a el
set -euo pipefail

if [ $# -ne 1 ]; then
  echo "Uso: $0 respaldos/edutrace-AAAAMMDD-HHMMSS.tar.gz[.age]"
  exit 1
fi
ARCHIVO="$(realpath "$1")"
cd "$(dirname "$0")/.."
if [ -f .env ]; then
  set -a
  source .env
  set +a
fi
: "${DATABASE_URL:?falta DATABASE_URL en .env}"
AVISOS_SERVICIO="${AVISOS_SERVICIO:-edutrace-avisos}"
SERVICIO="${SERVICIO:-edutrace-backend}"
SYSTEMCTL="${SYSTEMCTL:-sudo systemctl}"
SALUD="${SALUD:-http://127.0.0.1:${PORT:-8080}/readyz}"
BIN="${BIN:-bin/edutrace-respaldo}"
SEGURIDAD="${BACKUP_DIR:-respaldos}/antes-de-restaurar"
if [ ! -x "$BIN" ]; then
  go build -o "$BIN" ./cmd/respaldo
fi

echo "1. Verificando $ARCHIVO"
"$BIN" -verificar "$ARCHIVO"

read -r -p "Se detendrán $SERVICIO y $AVISOS_SERVICIO y sus bases se REEMPLAZARÁN por el respaldo. ¿Continuar? [s/N] " RESPUESTA
if [ "$RESPUESTA" != "s" ] && [ "$RESPUESTA" != "S" ]; then
  echo "Cancelado: no se cambió nada."
  exit 1
fi

echo "2. Respaldo de seguridad del estado actual en $SEGURIDAD"
"$BIN" -destino "$SEGURIDAD" -conservar 0
ACTUAL="$(ls -t "$SEGURIDAD"/edutrace-* | head -1)"

echo "3. Deteniendo los servicios"
$SYSTEMCTL stop "$SERVICIO"
$SYSTEMCTL stop "$AVISOS_SERVICIO" 2>/dev/null || true

echo "4. Restaurando"
if ! "$BIN" -restaurar "$ARCHIVO"; then
  echo " Falló la restauración: las bases no cambiaron"
  $SYSTEMCTL start "$AVISOS_SERVICIO" 2>/dev/null || true
  $SYSTEMCTL start "$SERVICIO"
  exit 1
fi

echo "5. Iniciando los servicios"
$SYSTEMCTL start "$AVISOS_SERVICIO" 2>/dev/null || true
$SYSTEMCTL start "$SERVICIO"
for _ in $(seq 1 30); do
  if curl -fsS "$SALUD" > /dev/null 2>&1; then
    echo " Restaurado. El estado anterior quedó en $ACTUAL, bórralo cuando confirmes que todo está bien."
    exit 0
  fi
  sleep 2
done

echo " EduTrace no arrancó con el respaldo, vuelvo al estado anterior"
$SYSTEMCTL stop "$SERVICIO"
$SYSTEMCTL stop "$AVISOS_SERVICIO" 2>/dev/null || true
"$BIN" -restaurar "$ACTUAL"
$SYSTEMCTL start "$AVISOS_SERVICIO" 2>/dev/null || true
$SYSTEMCTL start "$SERVICIO"
exit 1
