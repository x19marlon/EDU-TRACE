package backup

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"filippo.io/age"
	"github.com/marlon/edu-trace/internal/advices"
	"github.com/marlon/edu-trace/internal/auth"
	"github.com/marlon/edu-trace/internal/model"
	"github.com/marlon/edu-trace/internal/pgdb/pgtest"
)

// las pruebas necesitan pg_dump, pg_restore y psql
func needTools(t *testing.T) {
	t.Helper()
	for _, tool := range []string{"pg_dump", "pg_restore", "psql"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("falta %s (instala el cliente de PostgreSQL)", tool)
		}
	}
}

// base del core con una profesora, una materia, una clase y un taller con adjunto
func seed(t *testing.T) (string, *auth.Store) {
	t.Helper()
	needTools(t)
	url := pgtest.NewDB(t)
	s, err := auth.OpenStore(url, t.TempDir(), time.Hour)
	must(t, err)
	t.Cleanup(func() { s.Close() })
	prof, err := s.CreateUser("Elena", "elena@u.edu", "password123", auth.RoleTeacher)
	must(t, err)
	course, err := s.CreateCourse(prof.ID, "Programación I")
	must(t, err)
	group, err := s.CreateGroup(prof.ID, course.ID, "Grupo 1")
	must(t, err)
	files := []auth.FileUpload{{Name: "enunciado.txt", Body: strings.NewReader("suma de 1 a n")}}
	_, err = s.CreateAssignment(prof.ID, group.ID, "Taller 1", "Suma", "", nil, auth.AssignmentPolicy{AllowLate: true}, files)
	must(t, err)
	return url, s
}

// convierte un evento a JSON
func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	must(t, err)
	return b
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// crear, verificar y restaurar devuelve la base al momento del respaldo
func TestBackupAndRestore(t *testing.T) {
	ctx := context.Background()
	url, store := seed(t)
	dest := filepath.Join(t.TempDir(), "respaldos")
	path, s, err := Create(ctx, url, "", dest, time.Date(2026, 11, 1, 2, 30, 0, 0, time.UTC), nil)
	must(t, err)
	if filepath.Base(path) != "edutrace-20261101-023000.tar.gz" {
		t.Fatalf("nombre: %s", path)
	}
	if s.Users != 1 || s.Courses != 1 || s.Files != 1 || s.Notices != -1 {
		t.Fatalf("resumen: %+v", s)
	}
	if st, _ := os.Stat(path); st.Mode().Perm() != 0o600 {
		t.Fatalf("el respaldo debe ser solo del dueño: %v", st.Mode())
	}
	_, err = store.CreateUser("Tarde", "tarde@u.edu", "password123", auth.RoleStudent) // cambio despues del respaldo
	must(t, err)

	v, err := Verify(ctx, path, nil)
	must(t, err)
	if v != s {
		t.Fatalf("verificar: %+v, crear: %+v", v, s)
	}
	_, err = Restore(ctx, path, nil, url, "")
	must(t, err)
	if _, err := store.Authenticate("tarde@u.edu", "password123"); err == nil {
		t.Fatal("el usuario creado despues del respaldo no debia quedar")
	}
	if _, err := store.Authenticate("elena@u.edu", "password123"); err != nil {
		t.Fatalf("la profesora del respaldo debia volver: %v", err)
	}
}

// un respaldo dañado no toca la base
func TestRestoreDamagedKeepsDB(t *testing.T) {
	ctx := context.Background()
	url, store := seed(t)
	dir := t.TempDir()
	must(t, os.WriteFile(filepath.Join(dir, coreDump), []byte("no es un volcado"), 0o600))
	archive := filepath.Join(dir, "malo"+suffix)
	must(t, writeArchive(archive, dir, []string{coreDump}))
	if _, err := Restore(ctx, archive, nil, url, ""); err == nil {
		t.Fatal("un volcado dañado debia fallar")
	}
	if _, err := store.Authenticate("elena@u.edu", "password123"); err != nil {
		t.Fatalf("la base debia quedar como estaba: %v", err)
	}
}

// con clave publica el respaldo queda cifrado y sin la privada no se abre
func TestEncryptedBackup(t *testing.T) {
	ctx := context.Background()
	url, _ := seed(t)
	id, err := age.GenerateX25519Identity()
	must(t, err)
	recipients, err := ParseRecipients(id.Recipient().String())
	must(t, err)
	path, _, err := Create(ctx, url, "", t.TempDir(), time.Now(), recipients)
	must(t, err)
	if !Encrypted(path) {
		t.Fatalf("debia quedar cifrado: %s", path)
	}
	raw, err := os.ReadFile(path)
	must(t, err)
	if strings.Contains(string(raw), "elena@u.edu") {
		t.Fatal("el correo se lee en el archivo cifrado")
	}
	if _, err := Verify(ctx, path, nil); !errors.Is(err, ErrNeedIdentity) {
		t.Fatalf("sin clave privada: %v", err)
	}
	if s, err := Verify(ctx, path, []age.Identity{id}); err != nil || s.Users != 1 {
		t.Fatalf("con la clave privada: %+v %v", s, err)
	}
}

// el respaldo trae la base de avisos y se restaura en la suya
func TestBackupIncludesAvisos(t *testing.T) {
	ctx := context.Background()
	coreURL, _ := seed(t)
	avisosURL := pgtest.NewDB(t)
	a, err := advices.OpenStore(avisosURL)
	must(t, err)
	defer a.Close()
	ev := model.NoticeEvent{UserID: "u1", Name: "Ana", Email: "ana@u.edu", Kind: "review", Title: "Revisado", CreatedAt: time.Now()}
	must(t, a.Apply(ctx, advices.Event{ID: 1, Topic: model.TopicNotice, Payload: mustJSON(t, ev)}))
	path, s, err := Create(ctx, coreURL, avisosURL, t.TempDir(), time.Now(), nil)
	must(t, err)
	if s.Notices != 1 {
		t.Fatalf("avisos en el respaldo: %+v", s)
	}
	must(t, a.Apply(ctx, advices.Event{ID: 2, Topic: model.TopicNotice, Payload: mustJSON(t, ev)})) // aviso despues del respaldo
	_, err = Restore(ctx, path, nil, coreURL, avisosURL)
	must(t, err)
	list, err := a.List("u1")
	must(t, err)
	if len(list.Items) != 1 {
		t.Fatalf("debia quedar solo el aviso del respaldo: %d", len(list.Items))
	}
}

// un respaldo de SQLite de antes de la fase 4 se reconoce y no se restaura
func TestLegacyArchive(t *testing.T) {
	needTools(t)
	path := filepath.Join(t.TempDir(), "edutrace-20261001-000000.tar.gz")
	f, err := os.Create(path)
	must(t, err)
	gz := gzip.NewWriter(f)
	tw := tar.NewWriter(gz)
	must(t, tw.WriteHeader(&tar.Header{Name: legacyDB, Mode: 0o600, Size: 2, Typeflag: tar.TypeReg}))
	tw.Write([]byte("db"))
	tw.Close()
	gz.Close()
	f.Close()
	if _, err := Verify(context.Background(), path, nil); !errors.Is(err, ErrLegacy) {
		t.Fatalf("debia reconocer el respaldo viejo: %v", err)
	}
}

// la rotacion deja solo los ultimos
func TestPrune(t *testing.T) {
	dir := t.TempDir()
	for _, n := range []string{"edutrace-20261101-000000.tar.gz", "edutrace-20261102-000000.tar.gz.age", "edutrace-20261103-000000.tar.gz", "otro.txt"} {
		must(t, os.WriteFile(filepath.Join(dir, n), nil, 0o600))
	}
	removed, err := Prune(dir, 2)
	must(t, err)
	if len(removed) != 1 || filepath.Base(removed[0]) != "edutrace-20261101-000000.tar.gz" {
		t.Fatalf("borrados: %v", removed)
	}
	if _, err := os.Stat(filepath.Join(dir, "otro.txt")); err != nil {
		t.Fatal("no debe borrar archivos que no son respaldos")
	}
}
