#!/usr/bin/env bash
# Restaura un respaldo dentro de Kubernetes (lo que hace scripts/restaurar.sh con systemd)
# Uso: k8s/restaurar.sh edutrace-AAAAMMDD-HHMMSS.tar.gz[.age]
#   el archivo es un nombre dentro del volumen de respaldos (kubectl -n edutrace logs job/... lo muestra)
#   si esta cifrado: AGE_IDENTIDAD=~/ruta/clave-age.txt k8s/restaurar.sh ...
# Pasos: respaldo de seguridad, apaga server y avisos, restaura, los levanta y espera que esten listos.
# Si no arrancan, vuelve al respaldo de seguridad.
set -euo pipefail

NS=edutrace
ARCHIVO="${1:?Uso: $0 edutrace-AAAAMMDD-HHMMSS.tar.gz[.age]}"
ARCHIVO="/respaldos/${ARCHIVO#/respaldos/}" # siempre dentro del volumen
APPS=(server avisos) # los que escriben en las bases

echo "Cluster: $(kubectl config current-context)"
read -r -p "Se apagarán ${APPS[*]} y las bases se REEMPLAZARÁN por $ARCHIVO. ¿Continuar? [s/N] " RESPUESTA
[ "$RESPUESTA" = s ] || [ "$RESPUESTA" = S ] || { echo "Cancelado"; exit 1; }

IDENTIDAD_SECRET=""
CIFRA=$(kubectl -n "$NS" get secret edutrace-tokens -o jsonpath='{.data.BACKUP_RECIPIENT}' 2>/dev/null || true)
if [[ "$ARCHIVO" == *.age ]] || [ -n "$CIFRA" ]; then # tambien si el respaldo de seguridad saldra cifrado # la clave privada nunca vive en el cluster, se monta solo mientras dura
  [ -f "${AGE_IDENTIDAD:-}" ] || { echo "Hay respaldos cifrados: indica la clave privada con AGE_IDENTIDAD=archivo" >&2; exit 1; }
  IDENTIDAD_SECRET=edutrace-restaurar-identidad
  kubectl -n "$NS" create secret generic "$IDENTIDAD_SECRET" --from-file=identidad="$AGE_IDENTIDAD" --dry-run=client -o yaml | kubectl apply -f - >/dev/null
fi
limpiar() { [ -n "$IDENTIDAD_SECRET" ] && kubectl -n "$NS" delete secret "$IDENTIDAD_SECRET" --ignore-not-found >/dev/null; }
trap limpiar EXIT

# corre un Job con la plantilla del CronJob respaldo (mismas bases, CA y volumen) y otro comando
job() {
  local nombre="restaurar-$1-$(date +%s)"; shift
  kubectl -n "$NS" get cronjob respaldo -o json | python3 -I -c '
import json, sys
nombre, identidad, *cmd = sys.argv[1:]
cj = json.load(sys.stdin)
plantilla = cj["spec"]["jobTemplate"]["spec"]
plantilla["backoffLimit"] = 0 # un solo intento, el script decide
plantilla["ttlSecondsAfterFinished"] = 86400 # el Job y su registro se borran solos al dia siguiente
pod = plantilla["template"]["spec"]
c = pod["containers"][0]
c["command"] = ["/bin/bash", "-c"]
c["args"] = [" ".join(cmd)]
if identidad: # clave age montada solo para este Job
    pod.setdefault("volumes", []).append({"name": "identidad", "secret": {"secretName": identidad}})
    c.setdefault("volumeMounts", []).append({"name": "identidad", "mountPath": "/etc/age", "readOnly": True})
    c.setdefault("env", []).append({"name": "BACKUP_IDENTITY", "value": "/etc/age/identidad"})
print(json.dumps({"apiVersion": "batch/v1", "kind": "Job", "metadata": {"name": nombre, "labels": {"app": "operacion"}}, "spec": plantilla}))
' "$nombre" "$IDENTIDAD_SECRET" "$@" | kubectl -n "$NS" apply -f - >/dev/null
  local estado=""
  for _ in $(seq 1 600); do # hasta 10 minutos; termina en cuanto el Job acaba, bien o mal
    estado=$(kubectl -n "$NS" get "job/$nombre" -o jsonpath='{.status.succeeded}/{.status.failed}')
    [ "$estado" != "/" ] && break
    sleep 1
  done
  if [ "${estado%%/*}" != 1 ]; then # no termino bien
    kubectl -n "$NS" logs "job/$nombre" >&2 || true
    return 1
  fi
  kubectl -n "$NS" logs "job/$nombre"
}

levantar() { # devuelve las replicas guardadas y espera que esten listas
  for a in "${APPS[@]}"; do kubectl -n "$NS" scale "deploy/$a" --replicas="${REPLICAS[$a]}" >/dev/null; done
  for a in "${APPS[@]}"; do kubectl -n "$NS" rollout status "deploy/$a" --timeout=180s >/dev/null || return 1; done
  for a in "${APPS[@]}"; do # el Service tarda unos segundos mas que el rollout en mandarles trafico
    for _ in $(seq 1 30); do
      listos=$(kubectl -n "$NS" get endpointslices -l "kubernetes.io/service-name=$a" -o jsonpath='{range .items[*].endpoints[?(@.conditions.ready==true)]}x{end}')
      [ "${#listos}" -ge "${REPLICAS[$a]}" ] && break
      sleep 1
    done
  done
  sleep 5 # el ingress refresca su lista de pods unos segundos despues (al subir desde 0 da 503 mientras tanto)
}

echo "Revisando el respaldo…"
job verificar respaldo -verificar "$ARCHIVO" | tail -1

echo "Respaldo de seguridad del estado actual…"
SEGURIDAD=$(job seguridad 'respaldo -destino /respaldos/antes-de-restaurar -conservar 5 >&2 && ls -t /respaldos/antes-de-restaurar/edutrace-* | head -1' | tail -1) # kubectl logs junta stdout y stderr: la ruta es la ultima linea
echo "  $SEGURIDAD"

declare -A REPLICAS
for a in "${APPS[@]}"; do REPLICAS[$a]=$(kubectl -n "$NS" get "deploy/$a" -o jsonpath='{.spec.replicas}'); done
echo "Apagando ${APPS[*]}…"
for a in "${APPS[@]}"; do kubectl -n "$NS" scale "deploy/$a" --replicas=0 >/dev/null; done
for a in "${APPS[@]}"; do kubectl -n "$NS" wait --for=delete pod -l "app=$a" --timeout=120s >/dev/null 2>&1 || true; done

echo "Restaurando…"
if job restaurar respaldo -restaurar "$ARCHIVO" && levantar; then
  echo "✓ EduTrace funciona con $ARCHIVO"
  exit 0
fi

echo "✗ EduTrace no arrancó con el respaldo, vuelvo al estado anterior ($SEGURIDAD)" >&2
for a in "${APPS[@]}"; do kubectl -n "$NS" scale "deploy/$a" --replicas=0 >/dev/null; done
job deshacer respaldo -restaurar "$SEGURIDAD" && levantar && echo "Estado anterior recuperado" >&2
exit 1
