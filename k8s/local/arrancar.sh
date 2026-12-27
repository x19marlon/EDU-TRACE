#!/usr/bin/env bash
# Levanta EduTrace en minikube (perfil «edutrace») tal como se probo en la fase 7
# Uso: k8s/local/arrancar.sh            -> crea o reusa el cluster, construye, carga y aplica
#      k8s/local/arrancar.sh --sin-build -> no vuelve a construir las imagenes
# Necesita unos 5 GB de RAM libres. Al terminar: http://edutrace.localhost (o con Host: edutrace.localhost a la IP del nodo)
set -euo pipefail

PERFIL=edutrace
CNPG_VERSION=1.31.0
cd "$(dirname "$0")/../.."

# containerd (Docker como runtime no soporta namespaces de usuario) y Calico (para que se cumplan las NetworkPolicy)
if ! minikube -p "$PERFIL" status >/dev/null 2>&1; then
  minikube start -p "$PERFIL" --driver=docker --container-runtime=containerd --cni=calico \
    --memory=5g --cpus=4 --disk-size=20g \
    --extra-config=kubelet.feature-gates=UserNamespacesSupport=true,ProcMountType=true \
    --extra-config=apiserver.feature-gates=UserNamespacesSupport=true,ProcMountType=true
fi
kubectl config use-context "$PERFIL" >/dev/null

# minikube monta product_name y product_uuid encima de /sys del nodo; con eso el kernel no deja montar
# sysfs dentro del namespace de usuario del sandbox. Se desmontan (vuelven si el nodo se reinicia)
minikube -p "$PERFIL" ssh -- 'for f in product_uuid product_name; do while sudo umount /sys/devices/virtual/dmi/id/$f 2>/dev/null; do :; done; done'

# perfil seccomp del sandbox en el nodo (en produccion lo instala la fase 8)
minikube -p "$PERFIL" ssh -- 'sudo mkdir -p /var/lib/kubelet/seccomp/edutrace'
minikube -p "$PERFIL" cp deploy/docker/seccomp-sandbox.json /var/lib/kubelet/seccomp/edutrace/sandbox.json

# operador de PostgreSQL e ingress
kubectl apply --server-side -f "https://github.com/cloudnative-pg/cloudnative-pg/releases/download/v$CNPG_VERSION/cnpg-$CNPG_VERSION.yaml" >/dev/null
kubectl -n cnpg-system rollout status deploy/cnpg-controller-manager --timeout=300s
minikube -p "$PERFIL" addons enable ingress >/dev/null

# imagenes del PC (sin BuildKit hay que pasar BUILDPLATFORM a mano)
if [ "${1:-}" != "--sin-build" ]; then
  for t in server ia avisos sandbox operacion; do
    docker build -q --build-arg BUILDPLATFORM=linux/amd64 --target "$t" -t "edutrace-$t:dev" . >/dev/null
  done
  docker build -q --build-arg NEXT_PUBLIC_API_URL=http://edutrace.localhost -t edutrace-web:local web >/dev/null
fi
for i in server:dev ia:dev avisos:dev sandbox:dev operacion:dev web:local; do
  minikube -p "$PERFIL" image load --overwrite "edutrace-$i"
done

# claves (se crean la primera vez en ~/.config/edutrace/k8s-secretos.env) y manifiestos
k8s/secretos.sh ${SECRETOS:-} # SECRETOS=archivo para usar otras claves
kubectl apply -k k8s/local
kubectl -n edutrace rollout restart deploy >/dev/null # toma las imagenes recien cargadas
kubectl -n edutrace wait --for=condition=Ready cluster/edutrace-db --timeout=300s
for d in server web sandbox avisos ia; do kubectl -n edutrace rollout status "deploy/$d" --timeout=300s; done
echo "Listo: http://edutrace.localhost (IP del nodo: $(minikube -p "$PERFIL" ip))"
