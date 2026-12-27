package mudanza

import (
	"context"
	"database/sql"
	_ "embed"
	"errors"
	"path/filepath"
	"testing"
	"time"
	"github.com/marlon/edu-trace/internal/advices"
	"github.com/marlon/edu-trace/internal/auth"
	"github.com/marlon/edu-trace/internal/pgdb"
	"github.com/marlon/edu-trace/internal/pgdb/pgtest"
)

//go:embed testdata/core_sqlite.sql
var coreSchema string // esquema SQLite del core tal como quedo antes de la fase 1

//go:embed testdata/avisos_sqlite.sql
var avisosSchema string // esquema SQLite de avisos

// crea una base SQLite con el esquema y las filas dadas
func sqliteWith(t *testing.T, schema string, rows ...string) *sql.DB {
	t.Helper()
	path := filepath.Join(t.TempDir(), "vieja.db")
	db, err := sql.Open("sqlite", "file:"+path)
	must(t, err)
	_, err = db.Exec(schema)
	must(t, err)
	for _, r := range rows {
		_, err = db.Exec(r)
		must(t, err)
	}
	db.Close()
	src, err := OpenSQLite(path)
	must(t, err)
	t.Cleanup(func() { src.Close() })
	return src
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// filas de una instalacion vieja: profesor, materia, clase, taller con adjunto y registros de IA
var coreRows = []string{
	`INSERT INTO users (id, name, email, role, password_hash, created_at, email_notifications) VALUES ('u1', 'Elena', 'e@u.co', 'teacher', 'h', '2026-10-21T19:56:49.350649071Z', 0)`,
	`INSERT INTO courses (id, teacher_id, name, created_at, review_minutes_max) VALUES ('c1', 'u1', 'Prog I', '2026-10-21T20:00:00.000000000Z', 15)`,
	`INSERT INTO class_groups (id, course_id, name, join_code, created_at) VALUES ('g1', 'c1', 'G1', 'ABC', '2026-10-21T20:00:00.000000000Z')`,
	`INSERT INTO assignments (id, group_id, title, statement, created_at, allow_late, evaluation) VALUES ('a1', 'g1', 'T1', 'S', '2026-10-21T20:00:00.000000000Z', 1, 0)`,
	`INSERT INTO assignment_files (id, assignment_id, name, size, position) VALUES ('f1', 'a1', 'guia.pdf', 5, 0)`,
	`INSERT INTO ai_requests (at, kind, group_id, role, total_ms, ok) VALUES ('2026-10-21T20:00:00.000000000Z', 'feedback', 'g1', 'student', 10, 1)`,
	`INSERT INTO ai_requests (at, kind, group_id, role, total_ms, ok) VALUES ('2026-10-21T20:00:01.000000000Z', 'feedback', 'g1', 'student', 10, 0)`,
}

// pasa los datos, convierte tipos, ajusta secuencias y no deja meter datos encima
func TestCopyCore(t *testing.T) {
	ctx := context.Background()
	src := sqliteWith(t, coreSchema, coreRows...)
	url := pgtest.NewDB(t)
	s, err := auth.OpenStore(url, t.TempDir(), time.Hour) // esquema al dia
	must(t, err)
	s.Close()
	dst, err := pgdb.Open(url)
	must(t, err)
	defer dst.Close()

	counts, err := Copy(ctx, src, dst, false, false) // ensayo
	must(t, err)
	var users int
	must(t, dst.QueryRow(`SELECT count(*) FROM users`).Scan(&users))
	if users != 0 || len(counts) == 0 {
		t.Fatalf("el ensayo no debe guardar nada: %d usuarios", users)
	}

	_, err = Copy(ctx, src, dst, false, true)
	must(t, err)
	var notify, late bool
	var created time.Time
	var minutes float64
	must(t, dst.QueryRow(`SELECT u.email_notifications, u.created_at, a.allow_late, c.review_minutes_max FROM users u, assignments a, courses c`).Scan(&notify, &created, &late, &minutes))
	if notify || !late || minutes != 15 || !created.Equal(time.Date(2026, 10, 21, 19, 56, 49, 350649000, time.UTC)) {
		t.Fatalf("tipos mal convertidos: %v %v %v %v", notify, late, minutes, created)
	}
	var id int64
	must(t, dst.QueryRow(`INSERT INTO ai_requests (at, kind, role, total_ms, ok) VALUES (now(), 'x', 'y', 1, true) RETURNING id`).Scan(&id))
	if id != 3 {
		t.Fatalf("la secuencia debia seguir en 3, dio %d", id)
	}

	if _, err := Copy(ctx, src, dst, false, true); !errors.Is(err, ErrNotEmpty) {
		t.Fatalf("sin reemplazar no debe copiar encima: %v", err)
	}
	_, err = Copy(ctx, src, dst, true, true) // reemplazar deja solo lo de SQLite
	must(t, err)
	var requests int
	must(t, dst.QueryRow(`SELECT count(*) FROM ai_requests`).Scan(&requests))
	if requests != 2 {
		t.Fatalf("al reemplazar debian quedar las 2 filas de SQLite, hay %d", requests)
	}
}

// si una fila falla no se guarda ninguna
func TestCopyAllOrNothing(t *testing.T) {
	ctx := context.Background()
	src := sqliteWith(t, coreSchema, append(coreRows,
		`INSERT INTO sessions (token_hash, user_id, expires_at) VALUES ('t', 'u1', 'no es fecha')`)...)
	url := pgtest.NewDB(t)
	s, err := auth.OpenStore(url, t.TempDir(), time.Hour)
	must(t, err)
	s.Close()
	dst, err := pgdb.Open(url)
	must(t, err)
	defer dst.Close()
	if _, err := Copy(ctx, src, dst, false, true); err == nil {
		t.Fatal("una fecha invalida debia fallar")
	}
	var users int
	must(t, dst.QueryRow(`SELECT count(*) FROM users`).Scan(&users))
	if users != 0 {
		t.Fatal("tras un fallo no debe quedar nada copiado")
	}
}

// la base de avisos se copia igual
func TestCopyAvisos(t *testing.T) {
	ctx := context.Background()
	src := sqliteWith(t, avisosSchema,
		`INSERT INTO recipients (user_id, name, email, email_on) VALUES ('u1', 'Ana', 'a@u.co', 0)`,
		`INSERT INTO notifications (event_id, user_id, kind, title, created_at) VALUES (7, 'u1', 'review', 'Revisado', '2026-10-21T20:00:00.000000000Z')`)
	url := pgtest.NewDB(t)
	s, err := advices.OpenStore(url)
	must(t, err)
	defer s.Close()
	dst, err := pgdb.Open(url)
	must(t, err)
	defer dst.Close()
	_, err = Copy(ctx, src, dst, false, true)
	must(t, err)
	list, err := s.List("u1") // la app lee lo copiado
	must(t, err)
	if len(list.Items) != 1 || list.Items[0].Title != "Revisado" {
		t.Fatalf("aviso copiado: %+v", list)
	}
}
