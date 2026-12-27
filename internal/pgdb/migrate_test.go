package pgdb_test

import (
	"context"
	"sync"
	"testing"
	"testing/fstest"
	"github.com/marlon/edu-trace/internal/pgdb"
	"github.com/marlon/edu-trace/internal/pgdb/pgtest"
)

// dos migraciones de juguete
var sample = fstest.MapFS{
	"00001_a.sql": {Data: []byte("-- +goose Up\nCREATE TABLE IF NOT EXISTS a (id INT PRIMARY KEY);\n")},
	"00002_b.sql": {Data: []byte("-- +goose Up\nALTER TABLE a ADD COLUMN name TEXT NOT NULL DEFAULT '';\n")},
}

// abre una base vacia para la prueba
func open(t *testing.T) *pgdb.DB {
	t.Helper()
	db, err := pgdb.Open(pgtest.NewDB(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

// la primera vez aplica todo y la segunda no hace nada
func TestMigrateOnce(t *testing.T) {
	db := open(t)
	for i := 0; i < 2; i++ {
		v, err := db.Migrate(context.Background(), sample, ".")
		if err != nil || v != 2 {
			t.Fatalf("vuelta %d: version %d, error %v", i, v, err)
		}
	}
	if _, err := db.Exec(`INSERT INTO a (id, name) VALUES (1, 'x')`); err != nil { // las dos migraciones quedaron
		t.Fatal(err)
	}
}

// una base creada antes de las migraciones (fase 1) se adopta sin perder datos
func TestMigrateAdoptsExisting(t *testing.T) {
	db := open(t)
	if _, err := db.Exec(`CREATE TABLE a (id INT PRIMARY KEY); INSERT INTO a VALUES (7)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Migrate(context.Background(), sample, "."); err != nil {
		t.Fatal(err)
	}
	var name string
	if err := db.QueryRow(`SELECT name FROM a WHERE id = 7`).Scan(&name); err != nil { // la fila sigue y gano la columna nueva
		t.Fatal(err)
	}
}

// varias replicas arrancando a la vez: el candado deja migrar a una sola
func TestMigrateConcurrent(t *testing.T) {
	url := pgtest.NewDB(t)
	var wg sync.WaitGroup
	errs := make(chan error, 4)
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			db, err := pgdb.Open(url) // cada replica con su propio pool
			if err != nil {
				errs <- err
				return
			}
			defer db.Close()
			_, err = db.Migrate(context.Background(), sample, ".")
			errs <- err
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
}

// una migracion que falla se deshace entera y la version no avanza
func TestMigrateFailureRollsBack(t *testing.T) {
	db := open(t)
	bad := fstest.MapFS{
		"00001_a.sql": sample["00001_a.sql"],
		"00002_mala.sql": {Data: []byte("-- +goose Up\nCREATE TABLE c (id INT);\nSELECT columna_que_no_existe FROM a;\n")},
	}
	if _, err := db.Migrate(context.Background(), bad, "."); err == nil {
		t.Fatal("la migracion mala no fallo")
	}
	var c *string
	db.QueryRow(`SELECT to_regclass('c')::text`).Scan(&c)
	if c != nil { // la tabla c no debe quedar a medias
		t.Fatal("la migracion fallida dejo la tabla c")
	}
	v, err := db.Migrate(context.Background(), sample, ".") // con la migracion corregida avanza
	if err != nil || v != 2 {
		t.Fatalf("version %d, error %v", v, err)
	}
}

// mientras una replica corre la tarea, la otra se la salta; al terminar ya se puede volver a correr
func TestExclusive(t *testing.T) {
	url := pgtest.NewDB(t)
	a, b := open2(t, url), open2(t, url)
	inside, release := make(chan struct{}), make(chan struct{})
	done := make(chan bool)
	go func() {
		ran, err := a.Exclusive(context.Background(), "correo", func() { close(inside); <-release })
		if err != nil {
			t.Error(err)
		}
		done <- ran
	}()
	<-inside
	if ran, err := b.Exclusive(context.Background(), "correo", func() {}); err != nil || ran {
		t.Fatalf("la otra replica no debia correrla: %v %v", ran, err)
	}
	if ran, _ := b.Exclusive(context.Background(), "purga", func() {}); !ran {
		t.Fatal("una tarea distinta si debe correr")
	}
	close(release)
	if !<-done {
		t.Fatal("la primera replica debia correrla")
	}
	if ran, _ := b.Exclusive(context.Background(), "correo", func() {}); !ran {
		t.Fatal("al soltar el candado la otra replica debe poder correrla")
	}
}

// abre otra conexion a la misma base, como otra replica
func open2(t *testing.T, url string) *pgdb.DB {
	db, err := pgdb.Open(url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}
