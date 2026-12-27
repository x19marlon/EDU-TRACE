# Diseño: PostgreSQL y Kubernetes para EduTrace

Fecha: 2026-12-17 · Estado: aprobado, en ejecución por fases

## 1. Intención

EduTrace ya está dividido en microservicios (core, sandbox, ia, avisos y web) y corre en el
PC de desarrollo con `start.sh`. El objetivo es dar el siguiente paso hacia una arquitectura
profesional:

- cambiar SQLite por **PostgreSQL**, una base de datos de servidor;
- poder correr **varias réplicas** de los servicios;
- dejar que **Kubernetes** gestione la salud, los reinicios y las actualizaciones sin cortes.

El destino final es un servidor de Oracle Cloud «Always Free» (Ampere A1, ARM, 2 OCPU y
12 GB, un solo nodo) bajo `https://edutrace.ivanlastra.dev`. Ese servidor todavía no existe:
hay un reintento automático esperando capacidad. Mientras tanto, todo se prueba en el PC
con Docker y minikube.

## 2. Metas, no metas y antimetas

**Metas**

- PostgreSQL como única base: una base `edutrace` para el core y una base `avisos` para el
  servicio de avisos, cada una con su propio usuario sin acceso a la otra.
- El backend, la web, el sandbox y los avisos pueden correr con 2 réplicas sin duplicar
  trabajo ni perder datos.
- Kubernetes reinicia lo que se cae, deja de mandar tráfico a lo que no está listo y
  actualiza sin cortar visitas.
- Respaldos cifrados probados con restauración real.
- Todo reproducible en el PC (Docker y minikube) antes de producción (k3s en Oracle).

**No metas**

- Alta disponibilidad real ante la caída de la máquina: con un solo nodo no es posible.
  El diseño queda listo para crecer a 3 nodos cambiando réplicas.
- Prometheus y Grafana en esta etapa, porque son pesados para 12 GB.
- Cambiar la división en microservicios, los tokens internos o el patrón outbox.

**Antimetas** (lo que haría fracasar el trabajo aunque «funcione»)

- Perder o alterar datos reales en la mudanza: 16 usuarios, 6 materias, 11 entregas y los avisos.
- Debilitar el aislamiento del sandbox para que bubblewrap funcione dentro del contenedor.
- Tareas de fondo duplicadas con réplicas: avisos dobles o trabajos de IA procesados dos veces.
- Que `main` deje de funcionar con `start.sh` mientras se trabaja.

## 3. Restricciones

- Go 1.26, Next.js 15. Código sin alineación (no usar `gofmt -w`); comentarios en español
  por línea, al estilo de `compiler.go`.
- El servidor de producción es ARM; el PC es x86. Las imágenes deben construirse para las dos.
- 12 GB de RAM en producción, de los que Ollama con `llama3.2:3b` usa ~3 GB.
- El sandbox necesita user namespaces para bubblewrap.
- Trabajo en la rama `postgres-k8s`, con un commit por fase.

## 4. Enfoques considerados

| Enfoque | Resumen | Por qué sí o por qué no |
|---|---|---|
| **A. PostgreSQL dentro del clúster (elegido)** | CloudNativePG en k3s, réplicas del backend, la web, el sandbox y los avisos | Cumple todo: base profesional, réplicas y salud, sin costo ni terceros |
| B. SQLite + Kubernetes | Kubernetes solo para salud y reinicios; el backend con 1 réplica | No cambia la base, que era parte del pedido |
| C. PostgreSQL administrado (Neon/Supabase) | Base fuera del servidor | Más latencia (EE. UU.), límites del plan gratis y datos de estudiantes en un tercero |

## 5. Fases

Cada fase termina con criterios verificables y un commit.

### Fase 1 — PostgreSQL en el PC y cambio de motor

- PostgreSQL 17 en Docker (compose solo para la base) con las bases `edutrace` y `avisos`,
  cada una con su usuario.
- El driver `modernc.org/sqlite` se cambia por `pgx` (vía `database/sql`, `pgx/v5/stdlib`).
- Consultas: siguen escritas con `?`. Un envoltorio pequeño (`internal/pgdb`) los traduce a
  `$1, $2…` antes de mandarlas, sin tocar los `?` dentro de comillas. Así las 307 consultas
  no cambian de texto y el diff queda mínimo. El código no usa `LIKE`. Los errores de restricción se detectan por
  código SQLSTATE (`23505`, `23503`) y no por texto.
- Tipos: fechas en `TIMESTAMPTZ`, banderas en `BOOLEAN`, ids en `IDENTITY`.
- Transacciones: lo que hoy depende de `_txlock=immediate` se protege con bloqueos de
  fila. Tomar un trabajo de IA usa `FOR UPDATE OF j SKIP LOCKED` y cerrar una materia usa `FOR UPDATE`.
- Funciones propias de SQLite reemplazadas: `SUM(bool)` pasa a `COUNT(*) FILTER (WHERE …)`,
  `MAX/MIN(a, b)` a `GREATEST/LEAST`, `INSERT OR IGNORE` a `ON CONFLICT DO NOTHING`,
  `randomblob` a `md5(random())` y las columnas ambiguas en `ON CONFLICT` se califican con la tabla.
- Se eliminan la importación del JSON antiguo (`migrate.go`), `upgrade.go` y el subcomando
  `importar` de avisos, que dependían de SQLite. La mudanza de datos es la fase 4.
- Las pruebas corren contra PostgreSQL real: una base temporal por paquete de pruebas.
- Hecho cuando `go test ./...` pasa contra PostgreSQL, `start.sh` funciona igual y no
  quedan referencias a SQLite en los stores. La única excepción es la lectura de
  SQLite para la mudanza de la fase 4.

### Fase 2 — Esquema versionado (migraciones)

- `goose` (como librería, sin CLI aparte) con migraciones numeradas por servicio:
  `internal/auth/migrations/` y `internal/advices/migrations/`, embebidas en cada binario.
  `00001_inicial.sql` es el esquema de la fase 1 tal cual, que ya trae llaves foráneas,
  índices y restricciones. Usa `IF NOT EXISTS` para adoptar sin cambios las bases creadas en
  la fase 1, que no tienen tabla de versión.
- Desaparece `schema.sql`; `upgrade.go` ya se fue en la fase 1.
- `pgdb.Migrate` aplica las pendientes al abrir cada store. Cada migración corre en su
  transacción: si falla, se deshace entera y la versión no avanza. La versión de cada base
  queda en su tabla `goose_db_version`.
- Un candado de sesión de PostgreSQL (advisory lock) hace que, si arrancan varias réplicas a
  la vez, solo una migre y las demás esperen (reintento cada segundo, hasta 5 minutos). Por eso
  migrar al arrancar también es seguro en Kubernetes; el Job previo al despliegue de la
  fase 7 es opcional y sirve para que un fallo de migración no tumbe los pods.
- Reglas para una migración nueva:
  - Archivo `NNNNN_descripcion.sql` con el siguiente número, que empieza con `-- +goose Up`.
  - Nunca se edita una migración que ya está en `main`: se agrega otra.
  - Solo hacia adelante, sin `-- +goose Down`; para deshacer se escribe otra migración.
  - Compatibles hacia atrás (expandir y luego contraer): primero se agrega lo nuevo y el
    código usa las dos formas; la columna o tabla vieja se borra en una migración posterior,
    cuando ninguna versión desplegada la lee.
  - `CREATE INDEX CONCURRENTLY` no puede ir en transacción: va sola en su archivo con
    `-- +goose NO TRANSACTION`.
- Hecho cuando las dos bases muestran versión 1 en `goose_db_version`, la base de desarrollo
  de la fase 1 se adopta sin perder datos y las pruebas de `pgdb` cubren: aplicar una vez,
  adoptar, réplicas en paralelo y migración fallida.

### Fase 3 — Estado fuera de los procesos

Migración `00002_estado_compartido.sql` del core: tablas `rate_hits` e `inflight` y columna
`assignment_files.data`. Avisos no cambia de esquema.

- **Adjuntos de los talleres** en `assignment_files.data` (BYTEA). El tope de 30 MB por taller
  ya lo pone el handler. Crear, editar, copiar y borrar quedan en una sola transacción, así que
  no hay archivos huérfanos. Al abrir el store, `importAttachmentFiles` pasa a la base los que
  siguen en `data/assignments` (solo filas con `data` vacío; no borra el disco). Un adjunto sin
  contenido responde 404. `data/submissions` y `edutrace.json.migrated` son restos de la
  versión de archivos que ningún código lee.
- **Límites** (`login` por IP, `unirse` y `ia_hora` por usuario) en `rate_hits`: un intento
  por fila, ventana deslizante. `Take` usa `pg_advisory_xact_lock` por clave para que dos
  réplicas no tomen el último intento a la vez. La IP real sale de `X-Forwarded-For` solo con
  `TRUST_PROXY=true` (ya existía).
- **Una operación a la vez por usuario** (`compilar`, `ia`) en `inflight`, con marca que vence
  a los 5 minutos si el proceso muere sin soltarla.
- **Trabajos de IA:** `ClaimJob` ya usaba `SKIP LOCKED`. Se quita `ResetRunningJobs` (al
  arrancar una réplica devolvía a pendiente lo que otra estaba procesando). Ahora un trabajo
  en `procesando` con `started_at` más viejo que el plazo de Ollama + 1 minuto se retoma.
- **Tareas periódicas** con `Exclusive(nombre)`: candado de sesión `pg_try_advisory_lock`;
  si otra réplica lo tiene, esta pasada se salta.
  - `outbox`: una sola réplica entrega, en orden y sin duplicar.
  - `correo`: nadie recibe el resumen dos veces (core sin avisos remotos y servicio de avisos).
  - `purga`: además limpia `rate_hits` de más de un día e `inflight` vencidas; corre
    siempre, aunque `RETENTION_DAYS=0`.
- **Sondas** (paquete `probe`), delante de todas las rutas y sin clave ni sesión:
  - `/livez`: 200 si el proceso responde. Kubernetes reinicia el pod si falla.
  - `/readyz`: 200 si la base responde en 2 s y no se está apagando. Si falla, sale del
    balanceo sin reiniciarse. No mira IA, sandbox ni avisos: que se caiga otro servicio no
    debe sacar de servicio al core.
  - `/api/health` sigue igual como panel completo.
- **Apagado** con SIGTERM:
  1. `/readyz` pasa a 503.
  2. Se detienen los trabajos.
  3. `Shutdown` espera las peticiones en curso (25 s en core, 10 s en avisos).
  4. `WaitGroup` espera a los trabajos (un trabajo de IA a medias vuelve a pendiente).
  5. Se cierra la base.

  En Kubernetes, `terminationGracePeriodSeconds` debe ser mayor que 25 s, y un `preStop`
  con `sleep` de 5 s deja que el balanceador vea el 503.
- **Sigue por réplica, a propósito:** el estado de Ollama en caché 30 s, el despertador de la
  cola (las demás réplicas la revisan cada 30 s) y el semáforo del compilador en proceso (en
  Kubernetes se compila en el servicio sandbox).
- Hecho cuando dos backends con `DATA_DIR` distintos contra la misma base comparten adjuntos
  (subido en A, bajado idéntico en B), suman los intentos de login de ambos, no duplican
  avisos, correos ni trabajos, y se apagan sin cortar peticiones.

### Fase 4 — Mudanza de datos y respaldos

- **Mudanza** con `cmd/mudanza` (paquete `internal/mudanza`), de un solo uso:
  - Lee `data/edutrace.db` y `data-avisos/avisos.db` en solo lectura; no los borra.
  - Aplica las migraciones en las bases destino, revisa que SQLite no tenga llaves foráneas
    rotas y copia tabla por tabla en el orden de las llaves.
  - Convierte tipos: 0/1 a BOOLEAN, texto RFC 3339 a TIMESTAMPTZ (queda en microsegundos) y
    enteros a DOUBLE PRECISION donde toca. Rechaza textos con `\0`.
  - Ajusta las secuencias de identidad al mayor id copiado y compara los conteos tabla por
    tabla. Todo va en una transacción por base: si algo falla no queda nada a medias.
  - Al terminar abre el store, que pasa a la base los adjuntos de `data/assignments`.
  - `-ensayo` hace todo y deshace al final. Sin `-reemplazar` se niega si el destino tiene
    datos; con `-reemplazar` vacía las tablas en la misma transacción.
- **Respaldos** con `cmd/respaldo` (paquete `internal/backup`):
  - `pg_dump --format=custom` de las dos bases, en un `tar.gz` con `core.dump` y
    `avisos.dump`, cifrado con `age` si hay `BACKUP_RECIPIENT`. Los adjuntos van dentro de
    `core.dump`. La contraseña va por `PGPASSWORD`, nunca en la línea de comandos.
  - Antes de guardarlo lo lee entero con `pg_restore` y cuenta usuarios, materias, entregas,
    adjuntos y avisos. Se conservan los últimos `BACKUP_KEEP`.
  - `-verificar` descifra, descomprime y lee todo sin tocar ninguna base.
  - `-restaurar` reemplaza las bases en una sola transacción por base (`DROP SCHEMA public` y
    el volcado), con el rol de la app, que es dueño de su base. Si falla, la base queda como
    estaba.
  - `-simulacro` restaura en una base desechable (`BACKUP_DRILL_URL`, el nombre debe
    terminar en `_simulacro`) y abre el store de la app sobre ella. `respaldar.sh` lo corre
    después de cada respaldo si la variable está definida.
  - Un respaldo viejo de SQLite se reconoce y se rechaza con un mensaje que manda a extraerlo
    con `tar` y pasarlo con `cmd/mudanza`.
- `restaurar.sh`:
  1. verifica el respaldo y pide confirmación;
  2. saca un respaldo de seguridad del estado actual en `respaldos/antes-de-restaurar`;
  3. detiene los servicios y restaura;
  4. arranca y espera `/readyz`; si no arranca, vuelve al respaldo de seguridad.
- El servidor necesita `postgresql-client` de la misma versión mayor o más nueva que el
  servidor (lo instala `instalar_servidor.sh`).
- En Kubernetes (fase 7) lo mismo corre como CronJob que sube el respaldo a Object Storage.
- Hecho cuando la mudanza de los datos reales da conteos iguales, la app arranca con ellos y
  un respaldo cifrado pasa verificar, simulacro y restaurar con el rol de la app.

### Fase 5 — Contenedores

- **Imágenes** (todas con usuario sin privilegios y raíz de solo lectura):

  | Imagen | Base | Archivo | Tamaño aprox. |
  |---|---|---|---|
  | `edutrace-server` | distroless static | `Dockerfile`, objetivo `server` | 26 MB |
  | `edutrace-ia` | distroless static, con `syllabus/` | `Dockerfile`, objetivo `ia` | 17 MB |
  | `edutrace-avisos` | distroless static | `Dockerfile`, objetivo `avisos` | 23 MB |
  | `edutrace-sandbox` | debian trixie-slim con g++, bubblewrap y util-linux | `Dockerfile`, objetivo `sandbox` | 490 MB |
  | `edutrace-web` | distroless nodejs22, Next en modo `standalone` | `web/Dockerfile` | 300 MB |

  Ollama usa la imagen oficial `ollama/ollama`.
- **Construcción**: Go compila en la plataforma del equipo que construye para la de destino
  (`BUILDPLATFORM` y `TARGETARCH`), sin emular. Solo el `apt` del sandbox y el `npm` de la web
  corren emulados en arm64. El `.dockerignore` de la raíz es una lista de permitidos, así
  `.env`, `CREDENCIALES.txt`, `data/` y `respaldos/` nunca entran a una imagen.
- **La web lleva la dirección del backend escrita** al construir (`NEXT_PUBLIC_API_URL`, que
  también va en la CSP). Hay una imagen por dirección: la del CI usa
  `https://edutrace.ivanlastra.dev`.
- **El core** guarda `DATA_DIR` en `/tmp/datos`: con PostgreSQL esa carpeta solo sirve para
  importar adjuntos viejos y medir el disco, así que basta un tmpfs.
- **bubblewrap dentro del contenedor** (el mayor riesgo, ya validado). Lo mínimo que necesita:
  - un perfil seccomp, `deploy/docker/seccomp-sandbox.json`, que es el de Docker más `clone`,
    `unshare`, `mount`, `umount2` y `pivot_root`, para crear sus namespaces sin
    `CAP_SYS_ADMIN`;
  - `systempaths=unconfined`: el kernel no deja montar un `/proc` nuevo si el de Docker tiene
    rutas enmascaradas. En Kubernetes es `procMount: Unmasked`;
  - `/tmp` como tmpfs con `exec`, para correr el binario compilado;
  - nada más: sin `--privileged`, sin capacidades (`cap_drop: ALL`) y con `no-new-privileges`.
  - probado en un PC sin AppArmor; en Ubuntu 24.04 falta revisar AppArmor (ver decisiones).

  Probado desde código de estudiante: no hay red (ni internet ni DNS hacia el core), no se
  ve el entorno del servidor, máximo 8 procesos y 256 MB de memoria.
- **Arreglo de seguridad encontrado en la prueba**: el proceso `bwrap` padre queda visible en
  `/proc/1/environ` dentro del sandbox, y heredaba todas las variables del servidor
  (`SANDBOX_TOKEN` y, sin el servicio aparte, también las claves del `.env`). Ahora
  `choom`, `bwrap` y `prlimit` reciben solo `PATH` (`sandboxEnv` en
  `internal/compiler/sandbox.go`), con la prueba `TestSandboxHidesServerEnv`.
- **`compose.yaml`**: sin perfil solo levanta PostgreSQL, como lo usa `start.sh`. Con
  `--profile completo` levanta todo:
  - redes `sandbox` e `ia` internas: el sandbox no tiene salida y la ia solo habla con el
    core y con Ollama;
  - `ollama-modelo` descarga el modelo la primera vez;
  - los tokens internos salen del `.env`; si faltan se usan claves de desarrollo, que no
    salen de las redes internas;
  - usa los puertos 3000 y 8080, así que `start.sh` tiene que estar apagado.
- **GitHub Actions**:
  - `ci.yaml` gana un PostgreSQL 17 de servicio y el cliente 17 en el job del backend y en
    el de accesibilidad. Desde la fase 1 esos dos jobs no podían pasar sin base.
  - `imagenes.yaml` construye las cinco imágenes. En `main`, cuando el CI pasa, publica en
    `ghcr.io/<dueño>/edutrace-<imagen>` para amd64 y arm64, con etiquetas `<commit>` y
    `latest`. En un pull request que toca los Dockerfile solo prueba que construyan, en amd64.
- Hecho cuando las cinco imágenes construyen y, con `compose --profile completo`, se puede
  registrar una cuenta, compilar y correr código en el sandbox, los `/readyz` dan 200 y
  todos los servicios se apagan con código 0 ante SIGTERM.

### Fase 6 — Manifiestos de Kubernetes

- **Kustomize** en `k8s/`:
  - `base`: todo lo común, con nombres de imagen cortos (`edutrace-server`, …);
  - `local`: minikube. Imágenes `:dev` del PC, `http://edutrace.localhost` con ingress-nginx,
    y Ollama fuera del clúster (en el PC, con la GPU, por `host.minikube.internal`);
  - `produccion`: k3s en Oracle. Imágenes de `ghcr.io`, `https://edutrace.ivanlastra.dev`
    con Traefik y Let's Encrypt, y el respaldo continuo;
  - `componentes/respaldo-continuo`: WAL y copias base a Object Storage con el plugin
    barman-cloud. Se puede quitar sin tocar el resto.
- **PostgreSQL con CloudNativePG 1.31**: un `Cluster` `edutrace-db` de 1 instancia con la
  imagen `postgresql:17.12-minimal-trixie`, la misma versión que el PC.
  - `managed.roles` crea el usuario `avisos`, y los `Database` crean las bases `avisos` y
    `edutrace_simulacro`.
  - `pg_hba` impide que un usuario entre a la base del otro; equivale al `REVOKE CONNECT`
    de `deploy/postgres/init.sh`.
  - Las conexiones usan TLS con `sslmode=verify-full` contra la CA que crea el operador
    (`edutrace-db-ca`).
- **Migraciones**: no hay un Job aparte. Cada pod aplica las migraciones al arrancar con el
  candado de goose (fase 2), así que con 2 réplicas solo una las corre y la otra espera.
  Un Job separaría el paso, pero añade orden entre recursos sin ganar seguridad.
- **Réplicas**: server 2, web 2, sandbox 2, avisos 2, ia 1, ollama 1. Todos tienen:
  - actualización de a uno (`maxUnavailable: 0`) y PodDisruptionBudget;
  - requests y limits;
  - `/livez` y `/readyz`, más un `preStop` de 5 s para que el Service deje de mandar
    tráfico antes del SIGTERM;
  - usuario sin privilegios, raíz de solo lectura y sin token de la API de Kubernetes.
- **Sandbox**: `hostUsers: false` (namespace de usuario propio) con `procMount: Unmasked`, que
  es lo mismo que pedía Docker. Necesita Kubernetes 1.33 o más y un runtime que lo soporte;
  se prueba en la fase 7. El namespace exige el nivel de seguridad `baseline` y avisa en
  `restricted`.
- **NetworkPolicy**: todo prohibido por defecto, más el DNS para todos menos el sandbox.
  - El sandbox no tiene ninguna salida.
  - La ia solo llega a Ollama.
  - Solo el core, avisos y operación llegan a PostgreSQL.
  - Avisos sale a internet solo por SMTP, y Ollama solo por 443 para bajar el modelo.
  - Solo el controlador de ingress llega al core y a la web.
- **Entrada**: `/api` al core y el resto a la web, igual que el Caddyfile. En producción:
  - Traefik con cert-manager y un `ClusterIssuer` de Let's Encrypt;
  - los encabezados de seguridad del Caddyfile pasan al `Middleware` `seguridad`.
- **IP real de los clientes**: el proxy ahora es otro pod, así que el core acepta
  `X-Forwarded-For` desde las redes de `TRUSTED_PROXIES` (la red de pods). Antes solo lo
  aceptaba desde la misma máquina. Sin la variable, el comportamiento es el de antes.
- **Sondas**: el sandbox y la ia ganan `/livez` y `/readyz` sin clave, como el core y avisos.
- **CronJobs** con la imagen nueva `edutrace-operacion` (Alpine con `pg_dump` 17, rclone y
  los scripts):
  - `respaldo`, diario a las 02:30: respaldo, simulacro en `edutrace_simulacro` y subida
    con rclone si hay `RESPALDO_RCLONE`;
  - `vigilar`, cada 5 minutos: reemplaza a `vigilar.sh` con systemd y comparte el volumen
    de respaldos para revisar su edad.
- **Secrets**: `k8s/secretos.sh` los crea desde `~/.config/edutrace/k8s-secretos.env`, un
  archivo que nunca entra al repo. La primera vez genera claves aleatorias y nunca las
  imprime.
- Validado con `kubeconform -strict` contra Kubernetes 1.34 y los CRD reales de
  CloudNativePG, barman-cloud, cert-manager y Traefik: 36 objetos en local y 40 en
  producción. Los CronJobs de respaldo y vigilancia se probaron con la imagen real contra
  PostgreSQL. Falta levantarlo en un clúster, que es la fase 7.

### Fase 7 — Pruebas en minikube

- **Clúster**: `k8s/local/arrancar.sh` lo levanta tal como se probó.
  - Perfil `edutrace` de 5 GB y 4 CPU, Kubernetes 1.35, containerd 2.2 y Calico. Docker
    como runtime no soporta namespaces de usuario.
  - Ollama queda fuera, en el PC.
  - El clúster completo usa **2,3 GB** sin Ollama, contando el control plane, Calico, el
    ingress, el operador, PostgreSQL y los 9 pods de EduTrace.
- **Resultados** (2026-12-26):

  | # | Prueba | Resultado |
  |---|---|---|
  | 1 | Matar un pod del core y uno de la web con visitas continuas | 16.312 peticiones, 0 errores |
  | 2 | `rollout restart` de core y web con visitas continuas | 38.890 peticiones, 0 errores |
  | 3 | Red del sandbox | Desde el pod: sin base, core, internet, API ni DNS. Un pod de control con permiso sí llega. Desde código de estudiante: sin internet, sin tokens, 6 procesos como máximo |
  | 4 | Borrar el pod de PostgreSQL | Core y avisos pasan a «no listo» sin reiniciarse (0 reinicios) y vuelven solos en ~20 s |
  | 5 | Respaldo, simulacro y restauración | CronJob y simulacro bien; `k8s/restaurar.sh` volvió de 2 usuarios a 1 y de vuelta a 2 |
  | 6 | 20 compilaciones a la vez (20 usuarios) | Las 20 bien en 8,9 s; las tres primeras tandas de a 4 (2 pods × 2), o sea repartidas |

- **Arreglos que salieron de las pruebas**:
  - Las imágenes distroless usan `USER 65532:65532`: con el nombre `nonroot`, Kubernetes no
    puede comprobar `runAsNonRoot` y no arranca el pod.
  - `enableServiceLinks: false` en todos los pods. Kubernetes inyecta `AVISOS_PORT` e
    `IA_PORT` con forma `tcp://…` por los Service del mismo nombre, y rompían la dirección
    de escucha.
  - El overlay local permite a PostgreSQL el puerto 8443 de la API: Calico revisa el puerto
    ya traducido del Service, y en minikube la API escucha ahí (en k3s es 6443).
  - Nuevo `k8s/restaurar.sh`, el equivalente de `scripts/restaurar.sh` para el clúster:
    1. verifica el respaldo;
    2. saca un respaldo de seguridad;
    3. apaga server y avisos;
    4. restaura con un Job que usa la plantilla del CronJob `respaldo`;
    5. levanta todo y espera a que el ingress tenga los pods.

    Si la app no arranca, vuelve al respaldo de seguridad. La clave age de un respaldo
    cifrado se monta en un Secret que se borra al terminar.
- **Particularidades de minikube** (no aplican a k3s en una VM):
  - minikube monta `product_name` y `product_uuid` encima de `/sys` del nodo, y con eso el
    kernel no deja montar sysfs en el namespace de usuario del sandbox. `arrancar.sh` los
    desmonta.
  - El perfil seccomp del sandbox se copia al nodo en
    `/var/lib/kubelet/seccomp/edutrace/sandbox.json`. En producción es un paso de la
    fase 8.
- **Pendientes que no bloquean**:
  - El core reutiliza conexiones al sandbox y Kubernetes reparte por conexión. Con mucha
    carga, una réplica termina con más trabajo (las últimas tandas salieron de a 1–3).
  - En los primeros segundos de una caída de PostgreSQL, antes de que la sonda marque «no
    listo», las peticiones esperan al timeout en vez de fallar rápido.
  - La vuelta atrás de `k8s/restaurar.sh` cuando la app no arranca no se probó: no hubo
    forma de provocarla sin romper también el estado anterior.
  - La IA no se probó dentro del clúster, porque el Ollama del PC solo escucha en
    `127.0.0.1`.

### Fase 8 — Producción en Oracle con k3s

- k3s de un nodo en ARM, más CloudNativePG y cert-manager, Secrets de producción, el
  overlay `produccion`, el registro A `edutrace` en el DNS de `ivanlastra.dev`, la
  restauración de los datos y la repetición de las pruebas 1 a 4.
- Presupuesto de RAM: unos 7–8 GB en pico sobre 12 GB.
- `instalar_servidor.sh`, las unidades systemd, `desplegar.sh` y el sudoers quedan como plan
  B o se retiran.

### Fase 9 (opcional) — Despliegue automático

- CI/CD simple (el workflow actualiza la imagen en el clúster) o GitOps (Argo CD o Flux).
  Se decide cuando lo anterior esté estable.

## 6. Decisiones tomadas (por el diseñador, aceptadas)

1. Los archivos de tareas y entregas van en PostgreSQL, no en almacenamiento de objetos.
2. Las fechas se guardan como `TIMESTAMPTZ`.
3. `goose` para las migraciones.
4. CloudNativePG para operar PostgreSQL.
5. Traefik y cert-manager en lugar de Caddy.
6. `ghcr.io` para las imágenes.
7. Kustomize en lugar de Helm.
8. En minikube, Ollama queda fuera del clúster.

## 7. Aclaraciones de la revisión

- **IDENTITY solo para los ids enteros.** Afecta a `audit_log`, `ai_requests`, `feedback_ratings`,
  `notifications` y `outbox`. Los ids de texto (usuarios, materias, entregas y demás) no cambian,
  porque aparecen en URLs, la API y la web.
- **Respaldo canónico:** el `pg_dump` cifrado con `age`. Es portable y está probado en la fase 4.
  En producción lo hace un CronJob que lo sube a Object Storage. Los respaldos continuos de
  CloudNativePG son una capa adicional para recuperar hasta un minuto exacto. La llave privada
  de `age` nunca está en el servidor.
- **bubblewrap en el pod (fase 5):** se aceptaba seccomp y AppArmor `Unconfined` solo para el
  sandbox, siempre sin privilegios, sin `CAP_SYS_ADMIN` y sin red. Al probarlo hizo falta
  menos de seccomp: el perfil por defecto con cinco llamadas más, y además se desenmascara
  `/proc` (`procMount: Unmasked` en Kubernetes). AppArmor no se pudo probar porque el PC
  (Arch) no lo tiene. Ubuntu 24.04 limita los user namespaces con AppArmor, así que en la
  fase 7 u 8 puede hacer falta AppArmor `Unconfined` para el sandbox, que ya estaba
  aceptado. El plan B, el sandbox fuera del clúster con systemd, por ahora no hace falta.
- **Pendiente de decidir con el usuario:** cuándo pasa el PC a PostgreSQL y se fusiona la
  rama, y si el entorno de pruebas actual (`edutrace-pruebas-*`, `cd.yaml`) se lleva a Kubernetes.

## 8. Lo que queda al criterio de quien lo construye

- El nombre exacto de tablas y columnas nuevas (archivos, límites).
- El tamaño del pool de conexiones y los timeouts de PostgreSQL.
- Los valores concretos de requests y limits, que se ajustan después de medir en minikube.
- La herramienta para crear los Secrets en el clúster (un script o un archivo local
  ignorado por git).
