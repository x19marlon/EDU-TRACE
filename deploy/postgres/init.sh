#!/bin/sh
set -eu
psql -v ON_ERROR_STOP=1 -U postgres \
  -v core_pw="$EDUTRACE_DB_PASSWORD" -v avisos_pw="$AVISOS_DB_PASSWORD" <<'SQL'
CREATE ROLE edutrace LOGIN PASSWORD :'core_pw';
CREATE ROLE avisos LOGIN PASSWORD :'avisos_pw';
CREATE DATABASE edutrace OWNER edutrace;
CREATE DATABASE avisos OWNER avisos;
REVOKE CONNECT ON DATABASE edutrace FROM PUBLIC; -- avisos no puede leer la base del core
REVOKE CONNECT ON DATABASE avisos FROM PUBLIC; -- ni el core la de avisos
SQL