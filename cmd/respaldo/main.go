package main

import (
	"context"
	"database/sql"
	"flag"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"filippo.io/age"
	"github.com/marlon/edu-trace/internal/advices"
	"github.com/marlon/edu-trace/internal/auth"
	"github.com/marlon/edu-trace/internal/backup"
)

// lee una variable de entorno y si esta vacia usa el valor por defecto
func env(key, fallback string) string {
	if v := os.Getenv(key); v != "" { // la variable existe y tiene valor
		return v
	}
	return fallback
}

// muestra un error en la consola y termina el programa con codigo 1
func fail(format string, args ...any) {
	fmt.Fprintf(os.Stderr, "✗ "+format+"\n", args...) // escribe el error en la salida de errores
	os.Exit(1)
}

// herramienta de linea de comandos para crear, verificar, restaurar y ensayar respaldos
func main() {
	keepDefault, _ := strconv.Atoi(env("BACKUP_KEEP", "14")) // cuantos respaldos se guardan por defecto
	coreURL := flag.String("base", os.Getenv("DATABASE_URL"), "base PostgreSQL del core")
	avisosURL := flag.String("base-avisos", os.Getenv("AVISOS_DATABASE_URL"), "base PostgreSQL de avisos, vacio si no se usa")
	destDir := flag.String("destino", env("BACKUP_DIR", "respaldos"), "carpeta donde se guardan los respaldos")
	keep := flag.Int("conservar", keepDefault, "cuántos respaldos guardar (los más antiguos se borran, 0 no borra)")
	recipient := flag.String("destinatario", os.Getenv("BACKUP_RECIPIENT"), "clave pública age (age1…) con la que se cifran los respaldos")
	identity := flag.String("identidad", os.Getenv("BACKUP_IDENTITY"), "archivo con la clave privada age para verificar o restaurar un respaldo cifrado")
	verify := flag.String("verificar", "", "solo verificar este respaldo")
	restore := flag.String("restaurar", "", "REEMPLAZA las bases de -base y -base-avisos por este respaldo")
	drill := flag.String("simulacro", "", "restaura este respaldo en la base de -en y revisa que la app la abra")
	drillURL := flag.String("en", os.Getenv("BACKUP_DRILL_URL"), "base desechable para el simulacro; su nombre debe terminar en _simulacro")
	newKey := flag.Bool("generar-clave", false, "crear un par de claves age para cifrar los respaldos")
	flag.Parse()

	ctx := context.Background()
	ids, err := backup.LoadIdentities(*identity) // carga la clave privada si se indico
	if err != nil {
		fail("no se pudo leer la clave privada %s: %v", *identity, err)
	}
	switch {
	case *newKey: // generar un par de claves nuevo
		id, err := age.GenerateX25519Identity()
		if err != nil {
			fail("no se pudo generar la clave: %v", err)
		}
		fmt.Printf("# Clave privada: guárdala FUERA del servidor (gestor de contraseñas o USB). Sin ella no se pueden restaurar los respaldos.\n%s\n\n", id)
		fmt.Printf("# Clave pública: ponla en .env como BACKUP_RECIPIENT\n%s\n", id.Recipient())
	case *verify != "": // solo revisar que un respaldo este completo
		s, err := backup.Verify(ctx, *verify, ids)
		if err != nil {
			fail("%s no sirve: %v", *verify, err)
		}
		fmt.Printf("✓ %s está completo: %s\n", *verify, s)
	case *restore != "": // reemplazar las bases en uso
		if *coreURL == "" {
			fail("falta DATABASE_URL (o -base)")
		}
		s, err := backup.Restore(ctx, *restore, ids, *coreURL, *avisosURL)
		if err != nil {
			fail("no se pudo restaurar %s: %v", *restore, err)
		}
		fmt.Printf("✓ Restaurado %s: %s\n", filepath.Base(*restore), s)
	case *drill != "": // simulacro en una base desechable
		if err := runDrill(ctx, *drill, ids, *drillURL, *coreURL, *avisosURL); err != nil {
			fail("simulacro fallido: %v", err)
		}
	default: // sin opciones especiales se crea un respaldo nuevo
		if *coreURL == "" {
			fail("falta DATABASE_URL (o -base)")
		}
		recipients, err := backup.ParseRecipients(*recipient)
		if err != nil {
			fail("BACKUP_RECIPIENT no es una clave pública age válida: %v", err)
		}
		start := time.Now()
		path, s, err := backup.Create(ctx, *coreURL, *avisosURL, *destDir, start, recipients)
		if err != nil {
			fail("no se pudo crear el respaldo: %v", err)
		}
		st, _ := os.Stat(path)
		note := "sin cifrar"
		if backup.Encrypted(path) {
			note = "cifrado"
		}
		fmt.Printf("✓ %s (%.1f MB, %s, %s): %s\n", filepath.Base(path), float64(st.Size())/(1<<20), note, time.Since(start).Round(time.Millisecond), s)
		removed, err := backup.Prune(*destDir, *keep)
		if err != nil {
			fail("no se pudieron borrar los respaldos antiguos: %v", err)
		}
		for _, p := range removed {
			fmt.Printf("  borrado el respaldo antiguo %s\n", filepath.Base(p))
		}
	}
}

// nombre de la base de una direccion postgres://
func dbName(dsn string) string {
	u, err := url.Parse(dsn)
	if err != nil {
		return ""
	}
	return strings.TrimPrefix(u.Path, "/")
}

// restaura el respaldo en una base desechable, la abre con las migraciones de la app
// y compara los conteos con los del respaldo. el core y avisos se ensayan uno tras otro
func runDrill(ctx context.Context, archive string, ids []age.Identity, drillURL, coreURL, avisosURL string) error {
	name := dbName(drillURL)
	if !strings.HasSuffix(name, "_simulacro") { // proteccion contra borrar una base real
		return fmt.Errorf("la base del simulacro (-en o BACKUP_DRILL_URL) debe terminar en _simulacro, es %q", name)
	}
	if name == dbName(coreURL) || name == dbName(avisosURL) {
		return fmt.Errorf("la base del simulacro no puede ser la de la app")
	}
	start := time.Now()
	want, err := backup.Verify(ctx, archive, ids) // conteos del respaldo
	if err != nil {
		return err
	}
	if err := backup.RestoreOne(ctx, archive, ids, "core", drillURL); err != nil {
		return err
	}
	s, err := auth.OpenStore(drillURL, os.TempDir(), time.Hour) // la app la abre y aplica las migraciones nuevas
	if err != nil {
		return fmt.Errorf("la app no abre el core restaurado: %w", err)
	}
	s.Close()
	got := backup.Summary{Notices: -1}
	if err := count(drillURL, map[string]*int{"users": &got.Users, "courses": &got.Courses, "submissions": &got.Submissions, "assignment_files": &got.Files}); err != nil {
		return err
	}
	if want.Notices >= 0 { // ensaya avisos en la misma base, reemplazando el core
		if err := backup.RestoreOne(ctx, archive, ids, "avisos", drillURL); err != nil {
			return err
		}
		a, err := advices.OpenStore(drillURL)
		if err != nil {
			return fmt.Errorf("la app no abre avisos restaurado: %w", err)
		}
		a.Close()
		got.Notices = 0
		if err := count(drillURL, map[string]*int{"notifications": &got.Notices}); err != nil {
			return err
		}
	}
	if got != want {
		return fmt.Errorf("los conteos no coinciden: respaldo %s, restaurado %s", want, got)
	}
	fmt.Printf("✓ Simulacro de %s en %s (%s): %s\n", filepath.Base(archive), name, time.Since(start).Round(time.Millisecond), got)
	return nil
}

// cuenta las filas de cada tabla
func count(dsn string, tables map[string]*int) error {
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		return err
	}
	defer db.Close()
	for t, n := range tables {
		if err := db.QueryRow(`SELECT count(*) FROM ` + t).Scan(n); err != nil {
			return fmt.Errorf("contar %s: %w", t, err)
		}
	}
	return nil
}
