# EduTrace

![Go](https://img.shields.io/badge/Go-1.26-00ADD8?style=for-the-badge&logo=go&logoColor=white)
![TypeScript](https://img.shields.io/badge/TypeScript-5-3178C6?style=for-the-badge&logo=typescript&logoColor=white)
![Next.js](https://img.shields.io/badge/Next.js-15-000000?style=for-the-badge&logo=nextdotjs&logoColor=white)
![React](https://img.shields.io/badge/React-19-61DAFB?style=for-the-badge&logo=react&logoColor=black)
![Python](https://img.shields.io/badge/Python-3-3776AB?style=for-the-badge&logo=python&logoColor=white)
![C++](https://img.shields.io/badge/C++-17-00599C?style=for-the-badge&logo=cplusplus&logoColor=white)
![PostgreSQL](https://img.shields.io/badge/PostgreSQL-17-4169E1?style=for-the-badge&logo=postgresql&logoColor=white)
![Docker](https://img.shields.io/badge/Docker-Compose-2496ED?style=for-the-badge&logo=docker&logoColor=white)
![Kubernetes](https://img.shields.io/badge/Kubernetes-minikube_%7C_k3s-326CE5?style=for-the-badge&logo=kubernetes&logoColor=white)
![Ollama](https://img.shields.io/badge/Ollama-llama3.1-000000?style=for-the-badge&logo=ollama&logoColor=white)
![Status](https://img.shields.io/badge/Estado-Finalizado-brightgreen?style=for-the-badge)

Edutrace es plataforma de retroalimentación formativa para **Introducción a la Programación (C++)**. El estudiante escribe y compila su código en el navegador. Cada entrega se ejecuta con los casos de prueba del profesor, y una IA local (Ollama) prepara una propuesta de retroalimentación que el profesor revisa, edita, aprueba o descarta antes de que llegue al estudiante.

> EduTrace no califica sola. La IA propone; la decisión final siempre es del profesor.

## Contenido

- [EduTrace](#edutrace)
  - [Contenido](#contenido)
  - [Qué hace](#qué-hace)
  - [Arquitectura](#arquitectura)
  - [Cómo llegó a esta forma](#cómo-llegó-a-esta-forma)
  - [Formas de correrlo](#formas-de-correrlo)
    - [1. En el PC con `start.sh`](#1-en-el-pc-con-startsh)
    - [2. Todo en contenedores (Docker Compose)](#2-todo-en-contenedores-docker-compose)
    - [3. Kubernetes en el PC (minikube)](#3-kubernetes-en-el-pc-minikube)
  - [Configuración (`.env`)](#configuración-env)
  - [Kubernetes](#kubernetes)
    - [Resultados de las pruebas en minikube (fase 7)](#resultados-de-las-pruebas-en-minikube-fase-7)
  - [Seguridad del sandbox](#seguridad-del-sandbox)
  - [Respaldos y restauración](#respaldos-y-restauración)
  - [Pruebas, CI y CD](#pruebas-ci-y-cd)
  - [Scripts y comandos](#scripts-y-comandos)
  - [Estado](#estado)

## Qué hace

**Estudiante**
- Editor C++ con compilación y ejecución aisladas (`g++ -std=c++17` dentro de `bubblewrap`), con entrada estándar. Cuando un programa lee con `cin` después de mostrar un mensaje, la salida salta de línea sola, como en una terminal.
- Talleres con enunciado, archivos, fecha límite y casos de prueba: al compilar ve qué casos pasa; de los ocultos, solo si pasan.
- Si no compila o falla al ejecutar, ve en español qué significa cada error y en qué línea, sin usar la IA.
- Agrega sus propios casos de prueba, que corren con los del profesor y se guardan en su navegador.
- Practica con un banco de 43 ejercicios que se corrigen solos, desde entrada y salida hasta archivos de texto, y ve su progreso: notas, niveles por RAE y ejercicios resueltos.
- Entregas oficiales y su historial, con la revisión del profesor, el nivel por RAE y quién la aprobó.
- Puede preguntar sobre cada retroalimentación y responder si la entendió.
- Si la clase está en modo inmediato, también puede pedir retroalimentación formal o informal, pistas graduadas (de la más general a la más concreta, sin la solución) y chatear con un tutor de IA (hasta `AI_REQUESTS_PER_HOUR` pedidos por hora).
- Recibe avisos en la campana, y por correo si lo permite, cuando le devuelven o actualizan una revisión, le responden una pregunta o un monitor comenta su código.

**Para todos**
- Página de inicio pública en `/inicio`, con qué es EduTrace, cómo funciona y cómo se cuidan los datos. Quien entra a `/` sin sesión llega allí.
- Barra de búsqueda en la parte superior (`Ctrl+K`). Sin importar tildes ni mayúsculas, encuentra lo que cada rol puede ver: estudiantes, clases, talleres, materias, ejercicios y secciones.

**Profesor**
- Materias, clases con código de ingreso, talleres, casos de prueba y los 4 RAE oficiales del curso 33698.
- Cola automática: cada entrega oficial recibe una propuesta de la IA, con nota tentativa, niveles por RAE y una estimación de minutos de revisión.
- Panel de revisión para editar, aprobar o descartar la propuesta, con su historial en la bitácora. Con rúbrica de puntajes, la nota se calcula sola. Atajos: `Ctrl+S` guarda, `Ctrl+Enter` aprueba y devuelve, `Alt+↓` va a la siguiente entrega por revisar.
- En la clase:
  - modo de IA (supervisado o inmediato);
  - indicadores de tiempos, cola y comprensión con sus metas;
  - tiempo estimado de revisión por taller;
  - errores frecuentes;
  - rendimiento por RAE: el nivel lo marca el profesor y la nota también pesa. Si se aleja un poco del rango habitual del nivel, se señala con una flecha; si se aleja medio punto o más, queda en «Para revisar»;
  - exportación de notas y revisiones en CSV.
- **Historial de cursos** con las materias en curso y las de periodos anteriores, y **Cómo va el curso** con la participación, las revisiones pendientes, las notas y los RAE de todas las clases de una materia.
- Responde las preguntas de los estudiantes, y recibe un aviso si la IA falla.
- Marca un taller como **evaluación**: hasta su fecha límite, los estudiantes de la clase no pueden usar la IA ni el chat.
- Genera un código de un solo uso para que un estudiante que olvidó la contraseña la restablezca.
- Comparte la materia con otros profesores y la copia para el siguiente periodo (clases, talleres, casos, rúbricas, RAE y ejemplos).
- Elige, clase por clase, qué **ejemplos de sintaxis** ven sus estudiantes (ciclos, condicionales, arreglos, matrices, struct, archivos, `cmath`, operadores, palabras reservadas y más) y los va agregando a medida que avanza el curso.
- Ve el gráfico **Nota vs. esfuerzo**: ubica a cada estudiante en 9 cuadrantes según sus notas e intentos, y explica por categorías cómo va y qué necesita.
- Ve **alertas tempranas** (talleres vencidos sin entregar, inactividad, muchos errores seguidos, nivel bajo en RAE), detecta **código similar** entre entregas y genera un **reporte por estudiante** listo para imprimir o guardar en PDF.
- **Cierra el periodo** de una materia: ya no recibe entregas ni inscripciones y sus datos se borran solos después del plazo de conservación (`RETENTION_DAYS`).

**Monitor**
- Ve las entregas de las clases asignadas, comenta y marca el código, y responde preguntas. No califica ni ve las notas de los demás.
- Para su propio trabajo tiene todo lo de un estudiante: se inscribe con código, compila, entrega, practica y consulta su historial y su progreso, con los mismos límites de IA. No puede ser estudiante y monitor de la misma materia, porque para ser monitor ya debió cursarla; cada periodo copiado es una materia aparte.

**IA**
- Modelo local por Ollama (por defecto `llama3.1:8b`). Ningún dato sale del servidor y el modelo nunca recibe el nombre ni el email del estudiante.
- La retroalimentación sigue las tres preguntas de Hattie y Timperley e incluye observaciones de legibilidad, mantenibilidad y documentación. Si el modelo omite algo, se completa solo.
- Un filtro impide que la respuesta incluya la solución del ejercicio.
- Cada propuesta guarda qué modelo y qué versión del prompt la generó. No se muestra en pantalla; la exportación de revisiones de la clase incluye el modelo.

## Arquitectura

EduTrace está dividido en cinco servicios y usa PostgreSQL como única base de datos.

```mermaid
flowchart LR
    W["Navegador"] -->|"REST + SSE"| B["core (server) :8080"]
    W --> N["web (Next.js 15) :3000"]
    B --> S["sandbox :8090<br/>bubblewrap + g++"]
    B --> I["ia :8091"]
    I --> O["Ollama :11434"]
    B --> A["avisos :8092"]
    B --> D[("PostgreSQL 17<br/>base edutrace")]
    A --> DA[("PostgreSQL 17<br/>base avisos")]
    A --> M["SMTP"]
```

| Servicio | Programa | Qué hace | Réplicas en Kubernetes |
|---|---|---|---|
| **core** | `cmd/server` | API, sesiones, permisos, talleres, entregas, cola de propuestas y tareas periódicas | 2 |
| **web** | `web/` | Interfaz en Next.js 15 (React 19) | 2 |
| **sandbox** | `cmd/sandbox` | Compila y corre el código de los estudiantes con `bubblewrap`, sin red | 2 |
| **ia** | `cmd/ai_service` | Prompts, filtro anti-solución y llamadas a Ollama | 1 (Ollama es el cuello de botella) |
| **avisos** | `cmd/advices` | Avisos en la plataforma y por correo, con su propia base | 2 |

- Los servicios se hablan por HTTP con una clave compartida por servicio (`SANDBOX_TOKEN`, `IA_TOKEN`, `AVISOS_TOKEN`).
- El core y los avisos tienen **cada uno su base y su usuario**; ninguno puede leer la base del otro.
- Todo el estado está en PostgreSQL, así que cualquier réplica atiende cualquier petición:
  - sesiones, adjuntos y límites de uso viven en la base;
  - las tareas periódicas usan un candado de PostgreSQL (`pg_try_advisory_lock`), y solo una réplica las corre;
  - los avisos salen por una bandeja de salida (*outbox*): se entregan en orden, una sola vez.
- El esquema se versiona con migraciones `goose` (`internal/*/migrations`), que cada servicio aplica al arrancar bajo un candado. No hace falta un paso aparte.
- Cada servicio responde `/livez` (el proceso vive) y `/readyz` (está listo para recibir tráfico). El core además expone `/api/health` para el monitoreo.

**Paquetes de Go**

| Paquete | Qué hace |
|---|---|
| `internal/handler` | HTTP del core, cola de propuestas, gzip, CORS y confianza en el proxy |
| `internal/auth` | Acceso a datos y reglas de permisos en SQL, con sus migraciones |
| `internal/pgdb` | Conexión a PostgreSQL (pgx), migraciones y candados compartidos entre réplicas |
| `internal/compiler` | Sandbox y casos de prueba |
| `internal/sandbox` | Servicio sandbox: rutas, clave y límite de trabajos a la vez |
| `internal/ai`, `internal/ai_service` | Prompts, filtro anti-solución, secciones, calidad y el servicio de IA |
| `internal/advices`, `internal/outbox`, `internal/mail` | Servicio de avisos, bandeja de salida y envío por SMTP |
| `internal/backup` | Respaldo cifrado de las dos bases, verificación, simulacro y restauración |
| `internal/mudanza` | Paso único de los datos de SQLite a PostgreSQL |
| `internal/probe` | Sondas `/livez` y `/readyz` y apagado ordenado |
| `internal/practice` | Banco de ejercicios de práctica |
| `internal/examples` | Catálogo de ejemplos de sintaxis; una prueba compila cada uno y comprueba su salida |
| `internal/cpperrors` | Explicación en español de los errores de `g++` |
| `internal/similarity` | Detección de código similar (winnowing) |
| `internal/config`, `internal/model` | Variables de entorno y tipos compartidos |
| `syllabus/` | Documentos del curso para la IA, una carpeta por materia ([cómo funciona](syllabus/README.md)) |

## Cómo llegó a esta forma

EduTrace empezó como un monolito en Go con SQLite. Después se separó en microservicios y luego pasó a PostgreSQL y Kubernetes en nueve fases: las siete primeras completan la plataforma y las dos últimas solo la publican. El plan completo, las decisiones y los resultados de cada fase están en [docs/diseno-postgres-kubernetes.md](docs/diseno-postgres-kubernetes.md).

| Etapa | Qué cambió | Estado |
|---|---|---|
| Microservicios | El monolito se dividió en core, sandbox, ia, avisos y web | Hecho |
| Fase 1. PostgreSQL | El core y los avisos pasan de SQLite a PostgreSQL 17 con pgx | Hecho |
| Fase 2. Migraciones | Esquema versionado con `goose`, aplicado al arrancar | Hecho |
| Fase 3. Estado compartido | Sesiones, adjuntos, límites y tareas periódicas en la base, para correr varias réplicas | Hecho |
| Fase 4. Mudanza y respaldos | `cmd/mudanza` copia los datos de SQLite; respaldos con `pg_dump`, cifrado y simulacro | Hecho |
| Fase 5. Contenedores | Imágenes para los seis componentes, `compose.yaml` completo y construcción en CI | Hecho |
| Fase 6. Kubernetes | Manifiestos con CloudNativePG, políticas de red, sondas y respaldos programados | Hecho |
| Fase 7. Pruebas en minikube | Seis pruebas de caídas, actualizaciones, red, base, respaldos y carga | Hecho |
| Fase 8. Publicación | Montar el clúster ya probado en k3s en Oracle Cloud, bajo `edutrace.ivanlastra.dev` | Paso aparte, a la espera del servidor |
| Fase 9. Despliegue automático | Que el CI actualice el clúster publicado | Opcional |

## Formas de correrlo

Hay tres formas, de la más liviana a la más parecida a producción.

| Forma | Para qué | Comando |
|---|---|---|
| `start.sh` | Desarrollo diario, con recarga del frontend | `./start.sh` |
| Docker Compose | Probar todo en contenedores, como en producción | `docker compose --profile completo up -d --build` |
| minikube | Probar Kubernetes en el PC | `k8s/local/arrancar.sh` |

### 1. En el PC con `start.sh`

**Requisitos**
- Go 1.26 o superior.
- Node.js 20 o superior y npm.
- Docker, para levantar PostgreSQL (o un PostgreSQL 17 propio).
- `g++`, `bubblewrap` 0.8 o superior, y `prlimit` y `choom` (paquete `util-linux`).
- Ollama con el modelo `llama3.1:8b`. Se recomienda GPU: cada propuesta tarda unos 25 s.

```bash
cp .env.example .env
./start.sh
```

En `.env`, define `TEACHER_CODE`: es el código para crear cuentas de profesor.

`start.sh`:
- verifica las dependencias y descarga el modelo si falta;
- si `DATABASE_URL` apunta a `127.0.0.1:5432`, levanta PostgreSQL con `docker compose up -d postgres`;
- levanta el core en `http://127.0.0.1:8080` y el frontend en `http://localhost:3000`;
- reinstala las dependencias del frontend y reconstruye su caché solo cuando cambian; `./start.sh --limpio` la borra a la fuerza.

**Servicios separados.** Si `SANDBOX_URL`, `IA_URL` y `AVISOS_URL` están vacíos, el core hace ese trabajo dentro de su propio proceso. Si los defines, `start.sh` compila y arranca cada servicio aparte y espera a que responda:

```bash
SANDBOX_URL=http://127.0.0.1:8090
SANDBOX_TOKEN=   # openssl rand -hex 32
IA_URL=http://127.0.0.1:8091
IA_TOKEN=        # openssl rand -hex 32
AVISOS_URL=http://127.0.0.1:8092
AVISOS_TOKEN=    # openssl rand -hex 32
```

> Si cargas el `.env` a mano en la terminal, hazlo en un subshell, `(set -a; source .env; set +a; comando)`. Si no, las variables quedan exportadas y tapan los cambios que hagas después en el archivo.

**En Windows.** Solo para desarrollo. Abre **Git Bash** en la carpeta del proyecto y ejecuta `cp .env.example .env` y `./startW.sh`. Hace lo mismo que `start.sh`, y si falta Go, Node.js, `g++` u Ollama los instala con `winget`. En Windows no hay `bubblewrap`, así que el código de los estudiantes corre **sin aislamiento** (`SANDBOX=none`): no lo uses para recibir código de otras personas ni en producción.

**Datos de prueba** (un profesor, 5 estudiantes, talleres y entregas):

```bash
./scripts/seed_test_data.sh
```

### 2. Todo en contenedores (Docker Compose)

```bash
docker compose --profile completo up -d --build
```

- Levanta PostgreSQL, core, sandbox, ia, avisos, web y Ollama; la primera vez descarga el modelo `llama3.2:3b`.
- Usa los puertos 3000 y 8080, así que `start.sh` tiene que estar apagado.
- Las claves entre servicios tienen valores de desarrollo; para cambiarlas, define `SANDBOX_TOKEN`, `IA_TOKEN` y `AVISOS_TOKEN` en `.env`.
- Los servicios corren sin privilegios (`cap_drop: ALL`, `no-new-privileges`) y con la raíz de solo lectura.
- El sandbox está en una red sin salida a internet.

Las imágenes salen del `Dockerfile` de la raíz (targets `server`, `sandbox`, `ia`, `avisos` y `operacion`) y de `web/Dockerfile`. Son *distroless*, salvo la del sandbox (Debian con `g++` y `bubblewrap`) y la de operación (Alpine con el cliente de PostgreSQL 17 y `rclone`, para los respaldos y el monitoreo).

### 3. Kubernetes en el PC (minikube)

```bash
k8s/local/arrancar.sh              # construye las imágenes y despliega todo
k8s/local/arrancar.sh --sin-build  # usa las imágenes ya cargadas
minikube -p edutrace tunnel        # en otra terminal, para entrar por http://edutrace.localhost
```

`arrancar.sh`:
1. crea el perfil `edutrace` de minikube si no existe: containerd, Calico, 5 GB, 4 CPU y user namespaces;
2. instala CloudNativePG y el ingress de nginx;
3. copia al nodo el perfil seccomp del sandbox;
4. construye y carga las imágenes;
5. crea los Secrets con `k8s/secretos.sh`, aplica `k8s/local` y espera a que todo esté listo.

Es idempotente: se puede correr de nuevo sin romper nada. Las claves se generan la primera vez en `~/.config/edutrace/k8s-secretos.env` y nunca se imprimen. Ollama queda fuera del clúster, en el PC con la GPU.

Para apagarlo: `minikube -p edutrace stop`. Para borrarlo: `minikube -p edutrace delete`.

## Configuración (`.env`)

La lista completa está en [.env.example](.env.example). Para producción, en [deploy/produccion.env.example](deploy/produccion.env.example).

| Variable | Por defecto | Para qué |
|---|---|---|
| `PORT` / `HOST` | `8080` / `127.0.0.1` | Dirección del core |
| `DATABASE_URL` | PostgreSQL local | Base del core |
| `AVISOS_DATABASE_URL` | PostgreSQL local | Base del servicio de avisos |
| `ALLOWED_ORIGINS` | `http://localhost:3000` | Orígenes del frontend permitidos (CORS), separados por coma |
| `PUBLIC_URL` | el primero de `ALLOWED_ORIGINS` | Dirección pública, para los enlaces de los correos |
| `TEACHER_CODE` | vacío | Código para registrar profesores; vacío = deshabilitado |
| `COOKIE_SECURE` | `false` | `true` en producción con HTTPS |
| `TRUST_PROXY` | `false` | `true` detrás de un proxy, para usar la IP real del estudiante |
| `TRUSTED_PROXIES` | esta máquina | Redes del proxy en las que se confía (CIDR); en Kubernetes, la red de pods |
| `SANDBOX` | `bwrap` | `none` solo para desarrollo |
| `SANDBOX_URL`, `SANDBOX_TOKEN` | vacío | Servicio sandbox aparte y su clave |
| `IA_URL`, `IA_TOKEN` | vacío | Servicio de IA aparte y su clave |
| `AVISOS_URL`, `AVISOS_TOKEN` | vacío | Servicio de avisos aparte y su clave |
| `COMPILE_TIMEOUT_SECS` / `RUN_TIMEOUT_SECS` | `10` / `5` | Límites de compilación y ejecución |
| `MAX_SANDBOXES` | núcleos de la CPU | Programas que compilan o corren a la vez |
| `OLLAMA_BASE_URL` | `http://localhost:11434` | Servidor de Ollama |
| `OLLAMA_MODEL` | `llama3.1:8b` | Modelo |
| `OLLAMA_CONTEXT_SIZE` / `OLLAMA_TIMEOUT` | `6144` / `180` | Contexto del modelo y segundos máximos por respuesta |
| `AI_REQUESTS_PER_HOUR` | `20` | Pedidos a la IA por estudiante y por hora; `0` sin límite |
| `RETENTION_DAYS` | `180` | Días que se conservan los datos de un periodo cerrado; `0` no borra nada |
| `DATA_DIR` | `data` | Carpeta de adjuntos antiguos, que se pasan a la base al arrancar |
| `DISK_MIN_FREE_PERCENT` | `10` | Por debajo, `/api/health` avisa |
| `SMTP_HOST`, `SMTP_PORT`, `SMTP_USER`, `SMTP_PASSWORD`, `SMTP_FROM` | vacío, `587` | Avisos por correo; sin `SMTP_HOST` solo hay avisos en la plataforma |
| `BACKUP_DIR`, `BACKUP_KEEP`, `RESPALDO_REMOTO` | `respaldos`, `14`, vacío | Respaldos diarios |
| `BACKUP_RECIPIENT`, `BACKUP_IDENTITY` | vacío | Clave pública `age` con la que se cifran los respaldos, y archivo de la clave privada para restaurarlos |
| `BACKUP_DRILL_URL` | vacío | Base desechable para el simulacro de restauración; debe terminar en `_simulacro` |
| `ALERTA_URL`, `ALERTA_JSON`, `LATIDO_URL` | vacío | Alertas de `scripts/vigilar.sh` |

## Kubernetes

Los manifiestos están en [k8s/](k8s/) y se arman con Kustomize:

| Carpeta | Qué tiene |
|---|---|
| `k8s/base` | Los cinco servicios, Ollama, PostgreSQL, la red, el ingress y los trabajos de operación |
| `k8s/local` | Ajustes para minikube: imágenes locales, `edutrace.localhost` y Ollama del PC |
| `k8s/produccion` | Ajustes para k3s: imágenes de `ghcr.io`, HTTPS y respaldo continuo |
| `k8s/componentes/respaldo-continuo` | Copia continua de PostgreSQL a Object Storage (plugin barman-cloud) |

Qué incluye:
- **PostgreSQL con CloudNativePG** (clúster `edutrace-db`, PostgreSQL 17). El operador crea el usuario de avisos y las bases `avisos` y `edutrace_simulacro`, y se encarga del failover. Los servicios se conectan con TLS y verifican el certificado (`sslmode=verify-full`).
- **Réplicas y disponibilidad.** core, web, sandbox y avisos corren con 2 réplicas y un `PodDisruptionBudget`, así que una actualización o un nodo drenado nunca deja el servicio sin pods.
- **Sondas.** `/livez` reinicia un proceso colgado; `/readyz` saca del balanceo un pod que no está listo, por ejemplo mientras la base no responde.
- **Políticas de red** que niegan todo por defecto. Cada servicio solo habla con quien necesita. El sandbox no tiene salida a nada, ni siquiera al DNS.
- **Pods endurecidos**: usuario sin privilegios, raíz de solo lectura y sin capacidades. El sandbox, además, tiene su propio user namespace (`hostUsers: false`) y un perfil seccomp propio.
- **CronJobs de operación** con la imagen `edutrace-operacion`: `respaldo` cada día a las 02:30 (respaldo, verificación y simulacro) y `vigilar` cada 5 minutos (salud y alertas).
- **Secrets** creados por `k8s/secretos.sh`, que genera las claves que falten y nunca las imprime.

### Resultados de las pruebas en minikube (fase 7)

| # | Prueba | Resultado |
|---|---|---|
| 1 | Matar un pod del core y uno de la web con tráfico continuo | 16.312 peticiones, 0 errores |
| 2 | Actualizar core y web con tráfico continuo | 38.890 peticiones, 0 errores |
| 3 | Red del sandbox | Sin acceso a la base, al core, a internet, a la API de Kubernetes ni al DNS. El código del estudiante no ve las claves, corre como usuario sin privilegios y tiene límite de procesos |
| 4 | Borrar el pod de PostgreSQL | Los pods pasan a «no listo» sin reiniciarse y vuelven solos en unos 20 s |
| 5 | Respaldo y restauración | Respaldo, simulacro y restauración con `k8s/restaurar.sh` funcionan dentro del clúster |
| 6 | 20 estudiantes compilando a la vez | 200 compilaciones correctas en 8,9 s, repartidas entre las réplicas |

Todo el clúster, sin Ollama, usa unos 2,3 GB de RAM. El detalle, los problemas que aparecieron y cómo se arreglaron están en el [documento de diseño](docs/diseno-postgres-kubernetes.md#fase-7--pruebas-en-minikube).

## Seguridad del sandbox

El código de los estudiantes es código no confiable. Por eso, cada compilación y ejecución:
- corre dentro de `bubblewrap`, sin red, con un sistema de archivos mínimo y como usuario sin privilegios;
- tiene límites de tiempo, memoria, procesos y tamaño de salida (`prlimit`);
- recibe solo la variable `PATH`: no ve las claves ni la configuración del servidor;
- en contenedores, usa el perfil seccomp [deploy/docker/seccomp-sandbox.json](deploy/docker/seccomp-sandbox.json): el de Docker más lo justo para que `bubblewrap` cree sus namespaces;
- en Kubernetes, corre además en un pod con user namespace propio y sin ninguna salida de red.

## Respaldos y restauración

| Herramienta | Qué hace |
|---|---|
| `cmd/respaldo` | Hace `pg_dump` de las dos bases y las guarda en un solo archivo, cifrado con `age` si hay `BACKUP_RECIPIENT`. Lo lee entero para verificarlo, cuenta usuarios, entregas y avisos, y conserva los últimos `BACKUP_KEEP` |
| `cmd/respaldo -simulacro` | Restaura el respaldo en una base desechable y abre la app sobre ella, para comprobar que sirve de verdad |
| `scripts/respaldar.sh` | Respaldo diario en el servidor; con `RESPALDO_REMOTO` lo copia fuera con `rclone` |
| `scripts/restaurar.sh archivo` | Restaura en el servidor y vuelve atrás si EduTrace no arranca |
| `k8s/restaurar.sh archivo` | Restaura dentro del clúster: verifica, saca un respaldo de seguridad, detiene la app, restaura, la levanta y vuelve atrás si no responde |
| `cmd/mudanza` | Paso único de una instalación antigua con SQLite a PostgreSQL. Compara los conteos tabla por tabla y no deja nada a medias. `-ensayo` lo prueba sin guardar |

## Pruebas, CI y CD

```bash
docker compose up -d postgres     # las pruebas de Go crean bases temporales en este PostgreSQL
go test ./...
cd web && npx tsc --noEmit && npm run lint && npm run build
```

Para usar otro servidor de PostgreSQL en las pruebas, define `EDUTRACE_TEST_DATABASE_URL`. Las pruebas de respaldos se saltan si no están `pg_dump` y `pg_restore` 17.

GitHub Actions:
- **`ci.yaml`** corre esas mismas pruebas en cada *push* y pull request contra un PostgreSQL 17 real. Además corre `govulncheck`, `npm audit` y una revisión de accesibilidad WCAG 2.1 AA con axe sobre la aplicación funcionando.
- **`imagenes.yaml`** construye las imágenes. En un pull request solo comprueba que construyan. En `main`, si el CI pasó, las publica en `ghcr.io` para `amd64` y `arm64`.
- **`cd.yaml`** despliega en un servidor sin Kubernetes con `scripts/desplegar.sh`, que vuelve a la versión anterior si algo falla. Queda como plan B para publicar sin Kubernetes.

## Scripts y comandos

| Script | Para qué |
|---|---|
| `start.sh` / `startW.sh` | Desarrollo en Linux / Windows |
| `k8s/local/arrancar.sh` | Levanta todo en minikube |
| `k8s/secretos.sh [archivo]` | Crea o actualiza los Secrets del clúster sin imprimir las claves |
| `k8s/restaurar.sh archivo` | Restaura un respaldo dentro del clúster |
| `scripts/seed_test_data.sh` | Datos de prueba |
| `scripts/seed_activity.py` | Agrega estudiantes con perfiles variados para llenar el gráfico Nota vs. esfuerzo |
| `scripts/seed_rae_levels.py` | Carga los RAE oficiales y los niveles en una base que ya tenía datos de prueba |
| `scripts/prueba_carga.py N` | Envía N entregas y mide cuánto tarda la cola |
| `scripts/medir_ancho_banda.py` | Peso de las páginas y de la API |
| `scripts/instalar_servidor.sh` | Prepara un servidor sin Kubernetes (plan B) |
| `scripts/desplegar.sh [commit]` | Despliega en ese servidor y vuelve atrás si falla |
| `scripts/respaldar.sh` / `scripts/restaurar.sh` | Respaldo y restauración en ese servidor |
| `scripts/vigilar.sh` | Revisa la salud de EduTrace y envía alertas |
| `scripts/limpiar_historial.sh` | Quita del historial de git una carpeta subida por error |
| `go run ./cmd/mudanza` | Pasa los datos de SQLite a PostgreSQL |
| `go run ./cmd/respaldo` | Respaldo, verificación, simulacro o restauración de las bases |
| `go run ./cmd/aieval` | Compara modelos de IA con casos de evaluación |

En [deploy/](deploy/) están las unidades systemd, el Caddyfile y el perfil de AppArmor del servidor sin Kubernetes, y el perfil seccomp del sandbox.

## Estado

**La plataforma está terminada.** Todas sus funciones están hechas, corre con los servicios separados sobre PostgreSQL, en contenedores y en Kubernetes, y pasó las pruebas de la fase 7 en minikube.

- **Publicación.** Ponerla en internet es un paso aparte, que no cambia el código: montar el mismo clúster con k3s en un servidor ARM de Oracle Cloud Always Free, en `https://edutrace.ivanlastra.dev`, con el overlay `k8s/produccion`. Por ahora la región no tiene capacidad, y un reintento automático sigue pidiendo la máquina.
- **Mejoras posibles**, que no impiden usarla:
  - con mucha carga, una réplica del sandbox recibe más trabajo que la otra;
  - en los primeros segundos de una caída de la base, las peticiones esperan en vez de fallar rápido;
  - falta probar la vuelta atrás de `k8s/restaurar.sh` y el servicio de IA dentro del clúster.
