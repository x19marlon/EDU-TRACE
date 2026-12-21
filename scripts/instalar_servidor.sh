#!/usr/bin/env bash
# Prepara una maquina Ubuntu 24.04 (por ejemplo Oracle Cloud Always Free) para EduTrace
# con sus cinco servicios, Caddy con HTTPS, Ollama, respaldos diarios y vigilancia.
# Uso, desde el repo clonado en el home:  sudo EDUTRACE_DOMINIO=edutrace.ivanlastra.dev ./scripts/instalar_servidor.sh
# Se puede volver a correr: no borra datos ni cambia un .env que ya exista.
set -euo pipefail

DOMINIO="${EDUTRACE_DOMINIO:-edutrace.ivanlastra.dev}"
ORIGEN="$(cd "$(dirname "$0")/.." && pwd)" # repo desde donde se corre este script
REPO="${REPO:-$(git -C "$ORIGEN" remote get-url origin)}"
DESTINO=/opt/edutrace
NODE_MAJOR="${NODE_MAJOR:-24}"

paso() { echo -e "\n\033[1;34m==> $1\033[0m"; }
ok() { echo -e "\033[0;32m✓ $1\033[0m"; }
falla() { echo -e "\033[0;31m✗ $1\033[0m"; exit 1; }

[ "$(id -u)" -eq 0 ] || falla "Correlo con sudo"
grep -q 'Ubuntu' /etc/os-release || falla "Este script es para Ubuntu (24.04)"
ARQ="$(dpkg --print-architecture)" # arm64 en Oracle Ampere, amd64 en otras maquinas

paso "1. Paquetes del sistema"
export DEBIAN_FRONTEND=noninteractive
apt-get update -q
apt-get install -y -q git curl ca-certificates openssl build-essential bubblewrap util-linux sqlite3 postgresql-client rsync age caddy apparmor
ok "g++, bubblewrap, sqlite3, Caddy y herramientas"

paso "2. Go"
GO_VERSION="$(curl -fsSL 'https://go.dev/VERSION?m=text' | head -n 1)" # la ultima version estable
if [ "$(/usr/local/go/bin/go version 2>/dev/null | awk '{print $3}')" != "$GO_VERSION" ]; then
  curl -fsSL "https://go.dev/dl/$GO_VERSION.linux-$ARQ.tar.gz" -o /tmp/go.tar.gz
  rm -rf /usr/local/go
  tar -C /usr/local -xzf /tmp/go.tar.gz
  rm -f /tmp/go.tar.gz
fi
ln -sf /usr/local/go/bin/go /usr/local/bin/go # en el PATH de todos los usuarios
ok "$(go version)"

paso "3. Node.js $NODE_MAJOR"
if ! node -v 2>/dev/null | grep -q "^v$NODE_MAJOR\."; then
  curl -fsSL "https://deb.nodesource.com/setup_$NODE_MAJOR.x" | bash -
  apt-get install -y -q nodejs
fi
ok "Node $(node -v) y npm $(npm -v)"

paso "4. Ollama"
if ! command -v ollama > /dev/null; then
  curl -fsSL https://ollama.com/install.sh | sh
fi
systemctl enable --now ollama
ok "Ollama instalado (solo escucha en 127.0.0.1:11434)"

paso "5. Usuarios"
id edutrace > /dev/null 2>&1 || useradd --system --create-home --home-dir /var/lib/edutrace --shell /bin/bash edutrace
id edutrace-sandbox > /dev/null 2>&1 || useradd --system --no-create-home --shell /usr/sbin/nologin edutrace-sandbox
ok "edutrace (servicios) y edutrace-sandbox (solo compila y ejecuta)"

paso "6. Codigo en $DESTINO"
if [ ! -d "$DESTINO/.git" ]; then
  install -d -o edutrace -g edutrace "$DESTINO"
  sudo -u edutrace -H git clone "$REPO" "$DESTINO" || falla "No se pudo clonar $REPO como edutrace (si el repo es privado, agrega una deploy key en /var/lib/edutrace/.ssh)"
fi
for d in data data-avisos respaldos; do
  install -d -m 700 -o edutrace -g edutrace "$DESTINO/$d" # datos de estudiantes: solo el usuario edutrace
done
ok "Repo y carpetas de datos listos"

paso "7. Configuracion (.env)"
ENV="$DESTINO/.env"
if [ ! -f "$ENV" ]; then
  sed "s|DOMINIO_AQUI|$DOMINIO|g" "$DESTINO/deploy/produccion.env.example" > "$ENV"
  for clave in SANDBOX_TOKEN IA_TOKEN AVISOS_TOKEN; do
    sed -i "s|^$clave=CAMBIAR$|$clave=$(openssl rand -hex 32)|" "$ENV" # una clave distinta por servicio
  done
  sed -i "s|^TEACHER_CODE=CAMBIAR$|TEACHER_CODE=$(openssl rand -hex 8)|" "$ENV"
  ok "Creado $ENV con claves nuevas para $DOMINIO"
else
  ok "$ENV ya existe, no se toca"
fi
chown edutrace:edutrace "$ENV"
chmod 600 "$ENV"
grep -q '=CAMBIAR$' "$ENV" && falla "Quedan valores CAMBIAR en $ENV"
leer() { grep -E "^$1=" "$ENV" | tail -n 1 | cut -d= -f2-; }
# el sandbox no puede leer el .env: recibe solo lo que necesita
cat > /etc/edutrace-sandbox.env <<EOF
SANDBOX_TOKEN=$(leer SANDBOX_TOKEN)
SANDBOX_HOST=127.0.0.1
SANDBOX_PORT=8090
SANDBOX=bwrap
GPP_PATH=$(leer GPP_PATH)
COMPILE_TIMEOUT_SECS=$(leer COMPILE_TIMEOUT_SECS)
RUN_TIMEOUT_SECS=$(leer RUN_TIMEOUT_SECS)
MAX_OUTPUT_SIZE=$(leer MAX_OUTPUT_SIZE)
MAX_SANDBOXES=$(leer MAX_SANDBOXES)
EOF
chmod 600 /etc/edutrace-sandbox.env
ok "/etc/edutrace-sandbox.env con la misma clave del sandbox"

paso "8. Aislamiento con bubblewrap"
install -m 644 "$DESTINO/deploy/apparmor-bwrap" /etc/apparmor.d/bwrap
apparmor_parser -r /etc/apparmor.d/bwrap
if sudo -u edutrace-sandbox setpriv --no-new-privs bwrap --unshare-all --die-with-parent --ro-bind / / true 2> /tmp/bwrap.err; then
  ok "bwrap crea el sandbox"
else
  cat /tmp/bwrap.err
  echo "kernel.apparmor_restrict_unprivileged_userns=0" > /etc/sysctl.d/60-edutrace-bwrap.conf # plan B si el perfil no alcanza
  sysctl -q --system
  sudo -u edutrace-sandbox setpriv --no-new-privs bwrap --unshare-all --die-with-parent --ro-bind / / true || falla "bwrap sigue sin poder crear el sandbox"
  ok "bwrap crea el sandbox (con user namespaces habilitados por sysctl)"
fi

paso "9. Servicios systemd y permisos"
for u in edutrace-sandbox edutrace-ia edutrace-avisos edutrace-backend edutrace-web edutrace-respaldo edutrace-vigilar; do
  install -m 644 "$DESTINO/deploy/$u.service" /etc/systemd/system/
done
install -m 644 "$DESTINO/deploy/edutrace-respaldo.timer" "$DESTINO/deploy/edutrace-vigilar.timer" /etc/systemd/system/
visudo -cqf "$DESTINO/deploy/sudoers-edutrace" || falla "deploy/sudoers-edutrace tiene un error"
install -m 440 "$DESTINO/deploy/sudoers-edutrace" /etc/sudoers.d/edutrace # edutrace solo puede reiniciar sus servicios
systemctl daemon-reload
systemctl enable edutrace-sandbox edutrace-ia edutrace-avisos edutrace-backend edutrace-web
ok "Unidades instaladas y habilitadas al arrancar la maquina"

paso "10. Firewall (puertos 80 y 443)"
if command -v iptables > /dev/null && [ -f /etc/iptables/rules.v4 ]; then # imagenes de Oracle: bloquean todo menos SSH
  for p in 80 443; do
    iptables -C INPUT -p tcp --dport "$p" -m conntrack --ctstate NEW -j ACCEPT 2> /dev/null || iptables -I INPUT 1 -p tcp --dport "$p" -m conntrack --ctstate NEW -j ACCEPT
  done
  iptables -C INPUT -p udp --dport 443 -j ACCEPT 2> /dev/null || iptables -I INPUT 1 -p udp --dport 443 -j ACCEPT # HTTP/3
  netfilter-persistent save > /dev/null
fi
if command -v ufw > /dev/null && ufw status | grep -q 'Status: active'; then
  ufw allow 80/tcp && ufw allow 443
fi
ok "80 y 443 abiertos en la maquina (en Oracle abrelos tambien en la Security List)"

paso "11. Modelo de IA"
MODELO="$(leer OLLAMA_MODEL)"
ollama pull "$MODELO"
ok "Modelo $MODELO descargado"

paso "12. Primer despliegue (compila los 5 servicios y la web)"
sudo -u edutrace -H bash -c "cd $DESTINO && scripts/desplegar.sh" || falla "El despliegue fallo: journalctl -u edutrace-backend -u edutrace-ia -u edutrace-avisos -u edutrace-sandbox -u edutrace-web"
systemctl enable --now edutrace-respaldo.timer edutrace-vigilar.timer
systemctl start edutrace-respaldo.service # primer respaldo de una vez
ok "EduTrace corriendo, respaldo diario y vigilancia activos"

paso "13. Caddy con HTTPS para $DOMINIO"
[ -f /etc/caddy/Caddyfile.original ] || cp /etc/caddy/Caddyfile /etc/caddy/Caddyfile.original
install -m 644 "$DESTINO/deploy/Caddyfile" /etc/caddy/Caddyfile
install -d /etc/systemd/system/caddy.service.d
printf '[Service]\nEnvironment=EDUTRACE_DOMINIO=%s\n' "$DOMINIO" > /etc/systemd/system/caddy.service.d/edutrace.conf
systemctl daemon-reload
systemctl restart caddy
ok "Caddy sirve $DOMINIO y pide el certificado solo"

echo
echo "IP a la que apunta $DOMINIO: $(getent ahostsv4 "$DOMINIO" | awk 'NR==1{print $1}')"
echo "Debe ser la IP publica de esta maquina; si no, corrige el registro A en tu proveedor del dominio."
echo
echo "Codigo para registrarse como profesor: $(leer TEACHER_CODE)"
echo "Abre https://$DOMINIO"
