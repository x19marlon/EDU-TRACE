// Programa de un solo uso: pasa los datos de las bases SQLite de antes de la fase 1
// (data/edutrace.db y data-avisos/avisos.db) a las bases de PostgreSQL.
// Con -ensayo copia y compara todo pero deshace al final, sin cambiar nada.
package main

import (
	"context"
	"database/sql"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"time"
	"github.com/marlon/edu-trace/internal/advices"
	"github.com/marlon/edu-trace/internal/auth"
	"github.com/marlon/edu-trace/internal/mudanza"
	"github.com/marlon/edu-trace/internal/pgdb"
)

// muestra el error y termina
func fail(format string, args ...any) {
	fmt.Fprintf(os.Stderr, "✗ "+format+"\n", args...)
	os.Exit(1)
}

func main() {
	dataDir := flag.String("datos", envOr("DATA_DIR", "data"), "carpeta con edutrace.db y los adjuntos en assignments/")
	avisosFile := flag.String("avisos", filepath.Join(envOr("AVISOS_DATA_DIR", "data-avisos"), "avisos.db"), "base SQLite del servicio de avisos, se salta si no existe")
	coreURL := flag.String("base", os.Getenv("DATABASE_URL"), "base PostgreSQL del core")
	avisosURL := flag.String("base-avisos", os.Getenv("AVISOS_DATABASE_URL"), "base PostgreSQL de avisos")
	rehearse := flag.Bool("ensayo", false, "copia y compara todo dentro de una transaccion que se deshace: no cambia nada")
	replace := flag.Bool("reemplazar", false, "BORRA lo que tengan las bases PostgreSQL y deja solo lo de SQLite")
	flag.Parse()
	if *coreURL == "" {
		fail("falta DATABASE_URL (o -base)")
	}
	ctx := context.Background()
	coreFile := filepath.Join(*dataDir, "edutrace.db")
	migrate("core", ctx, coreFile, *coreURL, *rehearse, *replace, func() error { // crea el esquema con las migraciones del core
		s, err := auth.OpenStore(*coreURL, *dataDir, time.Hour)
		if err == nil {
			s.Close()
		}
		return err
	})
	if !*rehearse { // al reabrir el store se pasan a la base los adjuntos que siguen en disco
		s, err := auth.OpenStore(*coreURL, *dataDir, time.Hour)
		if err != nil {
			fail("pasar los adjuntos: %v", err)
		}
		s.Close()
		reportMissingFiles(*coreURL)
	}
	if _, err := os.Stat(*avisosFile); err != nil { // sin base de avisos vieja no hay nada mas
		fmt.Printf("· no hay %s, avisos no se copia\n", *avisosFile)
		return
	}
	if *avisosURL == "" {
		fail("existe %s pero falta AVISOS_DATABASE_URL (o -base-avisos)", *avisosFile)
	}
	migrate("avisos", ctx, *avisosFile, *avisosURL, *rehearse, *replace, func() error { // esquema del servicio de avisos
		s, err := advices.OpenStore(*avisosURL)
		if err == nil {
			s.Close()
		}
		return err
	})
}

// copia una base SQLite a su base PostgreSQL y muestra los conteos
func migrate(name string, ctx context.Context, file, url string, rehearse, replace bool, schema func() error) {
	src, err := mudanza.OpenSQLite(file)
	if err != nil {
		fail("%s: abrir %s: %v", name, file, err)
	}
	defer src.Close()
	dst, err := pgdb.Open(url)
	if err != nil {
		fail("%s: conectar a PostgreSQL: %v", name, err)
	}
	defer dst.Close()
	if err := schema(); err != nil { // tablas con las migraciones al dia
		fail("%s: crear el esquema: %v", name, err)
	}
	counts, err := mudanza.Copy(ctx, src, dst, replace || rehearse, !rehearse) // el ensayo vacia y copia pero deshace
	if errors.Is(err, mudanza.ErrNotEmpty) {
		fail("%s: %v. Prueba con -ensayo; para reemplazar haz antes un respaldo", name, err)
	}
	if err != nil {
		fail("%s: %v (no se guardo nada)", name, err)
	}
	var total int64
	for _, c := range counts {
		total += c.Postgres
		if c.SQLite > 0 {
			fmt.Printf("  %-22s %6d = %d\n", c.Table, c.SQLite, c.Postgres)
		}
	}
	verb := "copiadas"
	if rehearse {
		verb = "ensayadas (nada se guardo)"
	}
	fmt.Printf("✓ %s: %d tablas, %d filas %s, conteos iguales\n", name, len(counts), total, verb)
}

// avisa de los adjuntos que no se encontraron en disco
func reportMissingFiles(url string) {
	db, err := sql.Open("pgx", url)
	if err != nil {
		return
	}
	defer db.Close()
	var total, missing int
	db.QueryRow(`SELECT count(*), count(*) FILTER (WHERE data IS NULL) FROM assignment_files`).Scan(&total, &missing)
	if missing > 0 {
		fmt.Printf("! %d de %d adjuntos no estaban en disco: se descargan como 404\n", missing, total)
	} else if total > 0 {
		fmt.Printf("✓ %d adjuntos pasados a la base\n", total)
	}
}

// valor de una variable de entorno o el de respaldo
func envOr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}
