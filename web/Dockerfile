# syntax=docker/dockerfile:1
# Imagen de la web: Next.js en modo standalone sobre Node sin shell
# docker build -t edutrace-web --build-arg NEXT_PUBLIC_API_URL=https://edutrace.ivanlastra.dev web

# etapa 1: dependencias, se reutilizan mientras package-lock.json no cambie
FROM node:22-trixie-slim AS deps
WORKDIR /app
COPY package.json package-lock.json ./
RUN npm ci --no-audit --no-fund

# etapa 2: build de produccion
FROM deps AS build
COPY . .
# la direccion del backend queda escrita en el JavaScript y en la CSP al construir
ARG NEXT_PUBLIC_API_URL=http://localhost:8080
ENV NEXT_PUBLIC_API_URL=$NEXT_PUBLIC_API_URL NEXT_TELEMETRY_DISABLED=1
RUN npm run build

# etapa 3: solo el servidor standalone y los archivos estaticos, usuario nonroot (65532)
FROM gcr.io/distroless/nodejs22-debian13:nonroot AS web
WORKDIR /app
ENV NODE_ENV=production HOSTNAME=0.0.0.0 PORT=3000 NEXT_TELEMETRY_DISABLED=1
COPY --from=build /app/.next/standalone ./
COPY --from=build /app/.next/static ./.next/static
USER 65532:65532
EXPOSE 3000
CMD ["server.js"]
