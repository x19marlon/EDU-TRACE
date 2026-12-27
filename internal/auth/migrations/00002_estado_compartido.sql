-- estado que antes vivia en la memoria o el disco de cada proceso, para poder correr varias replicas
-- +goose Up

-- intentos que cuentan para los limites (login, unirse a clase, IA por hora)
CREATE TABLE rate_hits (
  key TEXT NOT NULL,
  at TIMESTAMPTZ NOT NULL
);
CREATE INDEX rate_hits_key ON rate_hits(key, at);

-- operaciones en curso por usuario (una compilacion o un pedido a la IA a la vez)
CREATE TABLE inflight (
  key TEXT PRIMARY KEY,
  token TEXT NOT NULL,
  until TIMESTAMPTZ NOT NULL
);

-- contenido de los adjuntos de los talleres, antes en data/assignments
ALTER TABLE assignment_files ADD COLUMN data BYTEA;
