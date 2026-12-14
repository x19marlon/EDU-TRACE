package main

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"time"
	"filippo.io/age"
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

// herramienta de linea de comandos para crear, verificar y restaurar respaldos
func main() {
	// lectura de las opciones de la linea de comandos
	keepDefault, _ := strconv.Atoi(env("BACKUP_KEEP", "14")) // cuantos respaldos se guardan por defecto
	dataDir := flag.String("datos", env("DATA_DIR", "data"), "carpeta de datos de EduTrace") // carpeta que se respalda
	avisosDir := flag.String("avisos", os.Getenv("AVISOS_DATA_DIR"), "carpeta de datos del servicio de avisos, vacio si no se usa") // base de avisos que va en el mismo respaldo
	destDir := flag.String("destino", env("BACKUP_DIR", "respaldos"), "carpeta donde se guardan los respaldos") // carpeta donde quedan los respaldos
	keep := flag.Int("conservar", keepDefault, "cuántos respaldos guardar (los más antiguos se borran)") // limite de respaldos guardados
	recipient := flag.String("destinatario", os.Getenv("BACKUP_RECIPIENT"), "clave pública age (age1…) con la que se cifran los respaldos") // clave publica para cifrar
	identity := flag.String("identidad", os.Getenv("BACKUP_IDENTITY"), "archivo con la clave privada age para verificar o restaurar un respaldo cifrado") // clave privada para descifrar
	verify := flag.String("verificar", "", "solo verificar este respaldo") // respaldo que se quiere revisar
	restore := flag.String("restaurar", "", "extraer este respaldo en la carpeta de -en") // respaldo que se quiere restaurar
	into := flag.String("en", "", "carpeta nueva donde extraer el respaldo (con -restaurar)") // destino de la restauracion
	newKey := flag.Bool("generar-clave", false, "crear un par de claves age para cifrar los respaldos") // generar claves nuevas
	flag.Parse() // procesa los argumentos recibidos

	ids, err := backup.LoadIdentities(*identity) // carga la clave privada si se indico
	if err != nil {
		fail("no se pudo leer la clave privada %s: %v", *identity, err)
	}
	switch {
	case *newKey: // generar un par de claves nuevo
		id, err := age.GenerateX25519Identity() // crea la clave privada
		if err != nil {
			fail("no se pudo generar la clave: %v", err)
		}
		fmt.Printf("# Clave privada: guárdala FUERA del servidor (gestor de contraseñas o USB). Sin ella no se pueden restaurar los respaldos.\n%s\n\n", id) // muestra la clave privada
		fmt.Printf("# Clave pública: ponla en .env como BACKUP_RECIPIENT\n%s\n", id.Recipient()) // muestra la clave publica
	case *verify != "": // solo revisar que un respaldo este completo
		s, err := backup.Verify(*verify, ids) // abre el respaldo y revisa la base
		if err != nil {
			fail("%s no sirve: %v", *verify, err)
		}
		fmt.Printf("✓ %s está completo: %s\n", *verify, s)
	case *restore != "": // extraer un respaldo en una carpeta nueva
		if *into == "" { // hace falta la carpeta destino
			fail("indica con -en la carpeta nueva donde extraer el respaldo")
		}
		if err := backup.Extract(*restore, *into, ids); err != nil { // descifra y descomprime el respaldo
			fail("no se pudo extraer %s: %v", *restore, err)
		}
		s, err := backup.Inspect(*into) // revisa que la base extraida funcione
		if err != nil {
			os.RemoveAll(*into) // borra lo extraido si no sirve
			fail("la base extraída no sirve: %v", err)
		}
		fmt.Printf("✓ Respaldo extraído en %s: %s\n", *into, s)
	default: // sin opciones especiales se crea un respaldo nuevo
		recipients, err := backup.ParseRecipients(*recipient) // valida la clave publica
		if err != nil {
			fail("BACKUP_RECIPIENT no es una clave pública age válida: %v", err)
		}
		start := time.Now() // inicio del cronometro
		path, s, err := backup.Create(*dataDir, *avisosDir, *destDir, start, recipients) // crea el respaldo comprimido y cifrado
		if err != nil {
			fail("no se pudo crear el respaldo: %v", err)
		}
		st, _ := os.Stat(path) // tamaño del archivo creado
		note := "sin cifrar"
		if backup.Encrypted(path) { // revisa si quedo cifrado
			note = "cifrado"
		}
		fmt.Printf("✓ %s (%.1f MB, %s, %s): %s\n", filepath.Base(path), float64(st.Size())/(1<<20), note, time.Since(start).Round(time.Millisecond), s) // resumen del respaldo
		removed, err := backup.Prune(*destDir, *keep) // borra los respaldos que sobran
		if err != nil {
			fail("no se pudieron borrar los respaldos antiguos: %v", err)
		}
		for _, p := range removed { // lista los respaldos borrados
			fmt.Printf("  borrado el respaldo antiguo %s\n", filepath.Base(p))
		}
	}
}
