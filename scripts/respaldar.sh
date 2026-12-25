#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")/.."
if [ -f .env ]; then
  set -a
  source .env
  set +a
fi

BIN="${BIN:-bin/edutrace-respaldo}"
if [ ! -x "$BIN" ]; then
  go build -o "$BIN" ./cmd/respaldo
fi
"$BIN"

if [ -n "${BACKUP_DRILL_URL:-}" ]; then # simulacro de restauracion del respaldo recien creado
  "$BIN" -simulacro "$(ls -t "${BACKUP_DIR:-respaldos}"/edutrace-* | head -1)"
fi

if [ -n "${RESPALDO_RCLONE:-}" ]; then # en Kubernetes: Object Storage, el remoto se configura con RCLONE_CONFIG_*
  echo "Subiendo los respaldos a $RESPALDO_RCLONE"
  rclone sync --include 'edutrace-*' "${BACKUP_DIR:-respaldos}/" "$RESPALDO_RCLONE"
fi

if [ -n "${RESPALDO_REMOTO:-}" ]; then
  echo "Copiando los respaldos a $RESPALDO_REMOTO"
  rsync -a --delete "${BACKUP_DIR:-respaldos}/" "$RESPALDO_REMOTO"
fi
