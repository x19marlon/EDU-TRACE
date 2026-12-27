# syntax=docker/dockerfile:1
# Imagenes del backend: server, ia, avisos, sandbox y operacion (la web tiene la suya en web/Dockerfile)
# Una imagen por objetivo, por ejemplo: docker build --target server -t edutrace-server .
# Necesita BuildKit (docker buildx), que llena BUILDPLATFORM, TARGETOS y TARGETARCH solo

# plataforma del equipo que construye, para compilar Go sin emular la otra arquitectura
ARG BUILDPLATFORM

# etapa 1: compila los binarios para la arquitectura de destino (amd64 o arm64)
FROM --platform=$BUILDPLATFORM golang:1.26-trixie AS go
ARG TARGETOS=linux
ARG TARGETARCH
WORKDIR /src
# primero las dependencias, asi se reutilizan mientras go.mod no cambie
COPY go.mod go.sum ./
RUN go mod download
COPY cmd ./cmd
COPY internal ./internal
# binarios estaticos sin rutas del equipo ni simbolos de depuracion
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -ldflags="-s -w" -o /out/ ./cmd/server ./cmd/ai_service ./cmd/advices ./cmd/sandbox ./cmd/respaldo

# core: sin shell ni paquetes, usuario nonroot (65532)
FROM gcr.io/distroless/static-debian13:nonroot AS server
WORKDIR /app
COPY --from=go /out/server /app/server
# escucha en todas las interfaces del contenedor, la red la limita compose o Kubernetes
# DATA_DIR en /tmp: solo sirve para importar adjuntos viejos y medir el disco, los datos viven en PostgreSQL
ENV HOST=0.0.0.0 PORT=8080 DATA_DIR=/tmp/datos
USER 65532:65532
EXPOSE 8080
ENTRYPOINT ["/app/server"]

# ia: el binario busca syllabus/ en la carpeta actual
FROM gcr.io/distroless/static-debian13:nonroot AS ia
WORKDIR /app
COPY --from=go /out/ai_service /app/ia
COPY syllabus /app/syllabus
ENV IA_HOST=0.0.0.0 IA_PORT=8091
USER 65532:65532
EXPOSE 8091
ENTRYPOINT ["/app/ia"]

# avisos: base de datos propia y correo
FROM gcr.io/distroless/static-debian13:nonroot AS avisos
WORKDIR /app
COPY --from=go /out/advices /app/avisos
ENV AVISOS_HOST=0.0.0.0 AVISOS_PORT=8092
USER 65532:65532
EXPOSE 8092
ENTRYPOINT ["/app/avisos"]

# sandbox: necesita g++, bubblewrap y util-linux (prlimit y choom)
FROM debian:trixie-slim AS sandbox
RUN apt-get update \
 && apt-get install -y --no-install-recommends g++ bubblewrap util-linux \
 && rm -rf /var/lib/apt/lists/* \
 && useradd --uid 10001 --no-create-home --home-dir /nonexistent --shell /usr/sbin/nologin sandbox
# fuera de /usr: el codigo del estudiante ve /usr en solo lectura y no debe ver el binario
COPY --from=go /out/sandbox /app/sandbox
ENV SANDBOX_HOST=0.0.0.0 SANDBOX_PORT=8090 SANDBOX=bwrap
USER 10001:10001
EXPOSE 8090
ENTRYPOINT ["/app/sandbox"]

# operacion: respaldos y vigilancia que corren como CronJob en Kubernetes
# pg_dump 17 como el servidor, rclone para subir los respaldos y lo que usa vigilar.sh
FROM alpine:3.25 AS operacion
RUN apk add --no-cache bash coreutils curl python3 rclone postgresql17-client \
 && adduser -D -H -u 10002 -s /sbin/nologin operacion
COPY --from=go /out/respaldo /usr/local/bin/respaldo
COPY scripts/respaldar.sh scripts/vigilar.sh /app/scripts/
ENV BIN=/usr/local/bin/respaldo BACKUP_DIR=/respaldos
WORKDIR /app
USER 10002:10002
ENTRYPOINT ["/app/scripts/respaldar.sh"]
