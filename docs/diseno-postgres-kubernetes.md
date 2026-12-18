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

- Archivos de tareas y entregas (`data/assignments`, `data/submissions`, menos de 1 MB hoy)
  en una tabla de PostgreSQL.
- Límites en memoria (login, unirse a clase, IA por hora) en una tabla compartida.
- Colas (outbox, trabajos de IA) con `FOR UPDATE SKIP LOCKED`. Tareas periódicas
  (retención, correo diario, borradores) con advisory locks.
- Salud dividida: `/livez` (proceso vivo), `/readyz` (puede hablar con su base) y
  `/api/health` como panel completo.
- Apagado ordenado: dejar de aceptar visitas, terminar las que están en curso, soltar
  trabajos y cerrar.
- Hecho cuando dos backends contra la misma base no duplican avisos ni trabajos y los
  límites cuentan entre ambos.

### Fase 4 — Mudanza de datos y respaldos

- Programa de un solo uso que copia de SQLite a PostgreSQL, respeta el orden de las llaves
  foráneas, convierte los tipos, ajusta las secuencias y compara los conteos tabla por tabla.
  Se ensaya primero con una copia.
- Respaldos con `pg_dump` y `pg_restore` de las dos bases, cifrados con `age`. Se adaptan
  `respaldar.sh`, `restaurar.sh` y el paquete `backup`. Simulacro de restauración obligatorio.

### Fase 5 — Contenedores

- Imágenes: backend, ia y avisos (distroless), sandbox (con g++ y bubblewrap), web (Next
  standalone). Ollama usa su imagen oficial.
- Construcción en dos etapas, usuario sin privilegios, sistema de archivos de solo lectura
  donde se pueda y multiarquitectura (amd64 y arm64).
- Registro: `ghcr.io`, construido por GitHub Actions en cada push a `main`.
- `docker compose` completo para desarrollo; `start.sh` se mantiene.
- Primero se valida bubblewrap dentro del contenedor con los permisos mínimos. Es el mayor
  riesgo del plan.

### Fase 6 — Manifiestos de Kubernetes

- Kustomize: `k8s/base`, `k8s/local` (minikube) y `k8s/produccion` (k3s en Oracle).
- PostgreSQL con el operador CloudNativePG: 1 instancia (puede crecer a 3), respaldos
  continuos a Oracle Object Storage (S3, 20 GB gratis).
- Réplicas: backend 2, web 2, sandbox 2, avisos 2, ia 1–2, ollama 1. Actualización de a una,
  PodDisruptionBudget y requests y limits de CPU y RAM.
- Job de migraciones antes de cada versión del core y de avisos.
- NetworkPolicy: todo prohibido por defecto. El sandbox no tiene red; la ia solo llega a
  ollama; solo el core llega a la base `edutrace` y solo avisos a `avisos`.
- Ingress: Traefik (incluido en k3s) más cert-manager con Let's Encrypt. Los encabezados
  de seguridad del Caddyfile actual pasan a un middleware de Traefik.
- Los Secrets se crean desde archivos locales que nunca se suben al repo. Un CronJob
  reemplaza a `vigilar.sh`.

### Fase 7 — Pruebas en minikube

- Clúster de unos 8 GB y 4 CPU con Calico (para que se respeten las NetworkPolicy). En local,
  Ollama queda fuera del clúster y usa la GPU.
- Pruebas que se deben pasar:
  1. Matar un pod del backend no corta el servicio.
  2. Una actualización con visitas continuas no produce ningún error.
  3. El sandbox no llega a internet ni a la base.
  4. Si PostgreSQL cae un momento, los pods quedan «no listos» pero no se reinician, y se
     recuperan solos.
  5. Respaldo y restauración completos.
  6. 20 compilaciones simultáneas se reparten entre las réplicas.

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
- **bubblewrap en el pod (fase 5):** se acepta seccomp y AppArmor `Unconfined` solo para el
  sandbox, siempre sin privilegios, sin `CAP_SYS_ADMIN` y sin red. Si hace falta más que eso,
  se consulta antes de seguir. El plan B es dejar el sandbox fuera del clúster con systemd.
- **Pendiente de decidir con el usuario:** cuándo pasa el PC a PostgreSQL y se fusiona la
  rama, y si el entorno de pruebas actual (`edutrace-pruebas-*`, `cd.yaml`) se lleva a Kubernetes.

## 8. Lo que queda al criterio de quien lo construye

- El nombre exacto de tablas y columnas nuevas (archivos, límites).
- El tamaño del pool de conexiones y los timeouts de PostgreSQL.
- Los valores concretos de requests y limits, que se ajustan después de medir en minikube.
- La herramienta para crear los Secrets en el clúster (un script o un archivo local
  ignorado por git).
