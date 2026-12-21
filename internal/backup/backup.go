package backup

// Respaldos de las bases PostgreSQL del core y de avisos con pg_dump. Cada respaldo es un
// tar.gz con core.dump y avisos.dump (formato propio de pg_dump), cifrado con age si hay clave.
// Los adjuntos de los talleres viven en la base desde la fase 3, asi que van dentro de core.dump.

import (
	"archive/tar"
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"
	"filippo.io/age"
)

// nombres de archivos que se usan en los respaldos
const (
	coreDump = "core.dump" // base del core
	avisosDump = "avisos.dump" // base del servicio de avisos, si se respalda
	legacyDB = "edutrace.db" // base SQLite de los respaldos de antes de la fase 4
	prefix = "edutrace-" // inicio del nombre de cada respaldo
	suffix = ".tar.gz" // respaldo comprimido
	encrypted = ".age" // extension extra si esta cifrado
)

// respaldo de antes de la fase 4, con SQLite: no se restaura con pg_restore
var ErrLegacy = errors.New("es un respaldo de SQLite (antes de la fase 4): extráelo con tar y pásalo con cmd/mudanza")

// error cuando el respaldo esta cifrado y no se dio la clave privada
var ErrNeedIdentity = errors.New("el respaldo está cifrado: indica la clave privada con -identidad o BACKUP_IDENTITY")

// convierte el texto de BACKUP_RECIPIENT en claves publicas, acepta varias separadas por coma
func ParseRecipients(text string) ([]age.Recipient, error) {
	text = strings.TrimSpace(strings.ReplaceAll(text, ",", "\n")) // una clave por linea
	if text == "" { // sin claves el respaldo queda sin cifrar
		return nil, nil
	}
	return age.ParseRecipients(strings.NewReader(text))
}

// lee las claves privadas desde un archivo
func LoadIdentities(path string) ([]age.Identity, error) {
	if path == "" { // no se indico archivo
		return nil, nil
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close() // cierra el archivo al terminar
	return age.ParseIdentities(f)
}

// indica si el respaldo esta cifrado por su extension
func Encrypted(path string) bool { return strings.HasSuffix(path, suffix+encrypted) }

// lector que descifra y al cerrarse cierra el archivo original
type archiveReader struct {
	io.Reader // contenido descifrado
	file *os.File // archivo cifrado en disco
}

// cierra el archivo original
func (a archiveReader) Close() error { return a.file.Close() }

// abre un respaldo y lo descifra si hace falta
func openArchive(path string, ids []age.Identity) (io.ReadCloser, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	if !Encrypted(path) { // sin cifrar se lee directo
		return f, nil
	}
	if len(ids) == 0 { // cifrado pero sin clave privada
		f.Close()
		return nil, ErrNeedIdentity
	}
	r, err := age.Decrypt(f, ids...) // lector que descifra mientras lee
	if err != nil {
		f.Close()
		return nil, fmt.Errorf("descifrar: %w", err)
	}
	return archiveReader{Reader: r, file: f}, nil
}

// direccion sin contraseña y variables de entorno para pg_dump, pg_restore y psql,
// asi la contraseña no aparece en la lista de procesos
func pgArgs(dsn string) (string, []string, error) {
	u, err := url.Parse(dsn)
	if err != nil || (u.Scheme != "postgres" && u.Scheme != "postgresql") {
		return "", nil, errors.New("la dirección de la base debe ser postgres://usuario:clave@host:puerto/base")
	}
	env := os.Environ()
	if u.User != nil {
		if pw, ok := u.User.Password(); ok { // la clave va por PGPASSWORD
			env = append(env, "PGPASSWORD="+pw)
			u.User = url.User(u.User.Username())
		}
	}
	return u.String(), env, nil
}

// corre una herramienta de PostgreSQL y devuelve su error con lo que dijo por stderr
func run(ctx context.Context, dsn string, stdin io.Reader, stdout io.Writer, name string, args ...string) error {
	conn, env, err := pgArgs(dsn)
	if err != nil {
		return err
	}
	cmd := exec.CommandContext(ctx, name, append(args, "--dbname="+conn)...)
	cmd.Env = env
	cmd.Stdin, cmd.Stdout = stdin, stdout
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = err.Error()
		}
		return fmt.Errorf("%s: %s", name, msg)
	}
	return nil
}

// vuelca una base a un archivo con el formato propio de pg_dump (sin comprimir, el tar.gz ya comprime)
func dump(ctx context.Context, dsn, dst string) error {
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600) // solo el dueño lo lee
	if err != nil {
		return err
	}
	err = run(ctx, dsn, nil, out, "pg_dump", "--format=custom", "--compress=0", "--no-owner", "--no-privileges")
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	return err
}

// cifra un archivo con las claves publicas y lo guarda en dst
func encryptFile(src, dst string, recipients []age.Recipient) error {
	in, err := os.Open(src) // archivo sin cifrar
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600) // archivo nuevo, falla si ya existe, solo el dueño lo lee
	if err != nil {
		return err
	}
	w, err := age.Encrypt(out, recipients...) // escritor que cifra
	if err == nil {
		_, err = io.Copy(w, in) // copia cifrando
		if cerr := w.Close(); err == nil { // termina el cifrado
			err = cerr
		}
	}
	if cerr := out.Close(); err == nil { // conserva el primer error que haya ocurrido
		err = cerr
	}
	return err
}

// resumen de lo que contiene un respaldo
type Summary struct {
	Users int // usuarios en la base
	Courses int // materias
	Submissions int // entregas
	Files int // adjuntos de los talleres
	Notices int // avisos en la base del servicio de avisos, -1 si el respaldo no la trae
}

// texto del resumen para la consola
func (s Summary) String() string {
	out := fmt.Sprintf("%d usuarios, %d materias, %d entregas, %d archivos de talleres", s.Users, s.Courses, s.Submissions, s.Files)
	if s.Notices >= 0 { // el respaldo trae la base de avisos
		out += fmt.Sprintf(", %d avisos", s.Notices)
	}
	return out
}

// crea un respaldo de la base del core y, si avisosURL no esta vacio, de la de avisos.
// lo verifica leyendolo entero y, si hay claves, lo cifra
func Create(ctx context.Context, coreURL, avisosURL, destDir string, now time.Time, recipients []age.Recipient) (string, Summary, error) {
	if err := os.MkdirAll(destDir, 0o700); err != nil {
		return "", Summary{}, err
	}
	work, err := os.MkdirTemp(destDir, ".respaldo-") // carpeta temporal, se borra al final
	if err != nil {
		return "", Summary{}, err
	}
	defer os.RemoveAll(work)
	files := []string{coreDump}
	if err := dump(ctx, coreURL, filepath.Join(work, coreDump)); err != nil { // vuelca el core
		return "", Summary{}, fmt.Errorf("respaldar el core: %w", err)
	}
	if avisosURL != "" { // vuelca avisos en el mismo respaldo
		if err := dump(ctx, avisosURL, filepath.Join(work, avisosDump)); err != nil {
			return "", Summary{}, fmt.Errorf("respaldar avisos: %w", err)
		}
		files = append(files, avisosDump)
	}
	s, err := Inspect(ctx, work) // lee los volcados enteros antes de darlos por buenos
	if err != nil {
		return "", Summary{}, err
	}
	name := filepath.Join(destDir, prefix+now.Format("20060102-150405")+suffix) // nombre con fecha y hora
	tmp := filepath.Join(work, "respaldo"+suffix)
	if err := writeArchive(tmp, work, files); err != nil {
		return "", Summary{}, err
	}
	if len(recipients) > 0 { // cifra si hay clave publica
		name += encrypted
		sealed := filepath.Join(work, "respaldo"+suffix+encrypted)
		if err := encryptFile(tmp, sealed, recipients); err != nil {
			return "", Summary{}, fmt.Errorf("cifrar: %w", err)
		}
		tmp = sealed
	}
	if err := os.Rename(tmp, name); err != nil { // mueve el respaldo terminado a su lugar final
		return "", Summary{}, err
	}
	return name, s, nil
}

// escribe un tar.gz con los volcados
func writeArchive(path, dir string, files []string) error {
	out, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	gz := gzip.NewWriter(out) // compresion
	tw := tar.NewWriter(gz) // empaquetado
	for _, name := range files {
		if err = addFile(tw, filepath.Join(dir, name), name); err != nil {
			break
		}
	}
	for _, c := range []io.Closer{tw, gz, out} { // cierra en orden y conserva el primer error
		if cerr := c.Close(); err == nil {
			err = cerr
		}
	}
	return err
}

// agrega un archivo al tar
func addFile(tw *tar.Writer, path, name string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return err
	}
	if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o600, Size: st.Size(), ModTime: st.ModTime(), Typeflag: tar.TypeReg}); err != nil {
		return err
	}
	_, err = io.Copy(tw, f)
	return err
}

// extrae los volcados de un respaldo en una carpeta nueva
func Extract(archive, dir string, ids []age.Identity) error {
	if _, err := os.Stat(dir); err == nil { // no se sobrescribe una carpeta existente
		return fmt.Errorf("%s ya existe: elige una carpeta nueva", dir)
	}
	in, err := openArchive(archive, ids) // abre y descifra
	if err != nil {
		return err
	}
	defer in.Close()
	gz, err := gzip.NewReader(in) // descomprime
	if err != nil {
		return err
	}
	defer gz.Close()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tr := tar.NewReader(gz)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		if h.Name == legacyDB { // respaldo viejo de SQLite
			return ErrLegacy
		}
		if h.Typeflag != tar.TypeReg || (h.Name != coreDump && h.Name != avisosDump) { // solo los dos volcados, sin rutas
			continue // los adjuntos sueltos de respaldos viejos no se extraen
		}
		out, err := os.OpenFile(filepath.Join(dir, h.Name), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err != nil {
			return err
		}
		_, err = io.Copy(out, tr)
		if cerr := out.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			return err
		}
	}
	if _, err := os.Stat(filepath.Join(dir, coreDump)); err != nil { // el respaldo debe traer el core
		return fmt.Errorf("el respaldo no tiene la base del core: %w", err)
	}
	return nil
}

// lee los volcados de una carpeta de principio a fin con pg_restore (si estan dañados falla)
// y cuenta las filas de las tablas principales
func Inspect(ctx context.Context, dir string) (Summary, error) {
	s := Summary{Notices: -1}
	core, err := countRows(ctx, filepath.Join(dir, coreDump))
	if err != nil {
		return s, fmt.Errorf("volcado del core: %w", err)
	}
	s.Users, s.Courses, s.Submissions, s.Files = core["users"], core["courses"], core["submissions"], core["assignment_files"]
	if _, err := os.Stat(filepath.Join(dir, avisosDump)); err == nil { // el respaldo trae avisos
		avisos, err := countRows(ctx, filepath.Join(dir, avisosDump))
		if err != nil {
			return s, fmt.Errorf("volcado de avisos: %w", err)
		}
		s.Notices = avisos["notifications"]
	}
	if core["goose_db_version"] == 0 { // un volcado sin la tabla de versiones no es de EduTrace
		return s, errors.New("el volcado del core no tiene la versión del esquema")
	}
	return s, nil
}

// convierte un volcado a SQL y cuenta las filas de cada COPY, sin tocar ninguna base
func countRows(ctx context.Context, path string) (map[string]int, error) {
	cmd := exec.CommandContext(ctx, "pg_restore", "--data-only", "--file=-", path)
	out, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("pg_restore: %w (instala el cliente de PostgreSQL)", err)
	}
	counts := map[string]int{}
	r := bufio.NewReaderSize(out, 1<<16)
	table := "" // tabla del COPY en curso
	start := true // la linea que sigue empieza al principio
	for {
		line, isPrefix, err := r.ReadLine() // las filas con adjuntos pueden ser muy largas
		if err == io.EOF {
			break
		}
		if err != nil {
			cmd.Wait()
			return nil, err
		}
		if start {
			switch {
			case table == "" && bytes.HasPrefix(line, []byte("COPY public.")): // empieza una tabla
				name := line[len("COPY public."):]
				table = string(name[:bytes.IndexAny(name, " (")])
			case table != "" && string(line) == `\.`: // termina la tabla
				table = ""
			case table != "":
				counts[table]++ // una fila
			}
		}
		start = !isPrefix
	}
	if err := cmd.Wait(); err != nil {
		return nil, fmt.Errorf("pg_restore: %s", strings.TrimSpace(stderr.String()))
	}
	return counts, nil
}

// verifica que un respaldo se pueda descifrar, descomprimir y leer entero
func Verify(ctx context.Context, archive string, ids []age.Identity) (Summary, error) {
	dir, err := os.MkdirTemp("", "edutrace-verificar-")
	if err != nil {
		return Summary{}, err
	}
	defer os.RemoveAll(dir)
	dir = filepath.Join(dir, "x") // Extract pide una carpeta que no exista
	if err := Extract(archive, dir, ids); err != nil {
		return Summary{}, err
	}
	return Inspect(ctx, dir)
}

// reemplaza todo el contenido de una base por el de un volcado, en una sola transaccion:
// si algo falla la base queda como estaba
func restoreDump(ctx context.Context, dumpFile, dsn string) error {
	sqlText, err := os.CreateTemp("", "edutrace-restaurar-*.sql")
	if err != nil {
		return err
	}
	defer os.Remove(sqlText.Name())
	defer sqlText.Close()
	sqlText.WriteString("DROP SCHEMA public CASCADE;\nCREATE SCHEMA public;\n") // borra todo, tambien tablas que el volcado no trae
	cmd := exec.CommandContext(ctx, "pg_restore", "--no-owner", "--no-privileges", "--file=-", dumpFile)
	cmd.Stdout = sqlText
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("pg_restore: %s", strings.TrimSpace(stderr.String()))
	}
	if _, err := sqlText.Seek(0, io.SeekStart); err != nil {
		return err
	}
	return run(ctx, dsn, sqlText, io.Discard, "psql", "--quiet", "--no-psqlrc", "--set=ON_ERROR_STOP=1", "--single-transaction", "--file=-")
}

// restaura un respaldo en las bases. avisosURL vacio salta avisos aunque el respaldo lo traiga
func Restore(ctx context.Context, archive string, ids []age.Identity, coreURL, avisosURL string) (Summary, error) {
	dir, err := os.MkdirTemp("", "edutrace-restaurar-")
	if err != nil {
		return Summary{}, err
	}
	defer os.RemoveAll(dir)
	dir = filepath.Join(dir, "x")
	if err := Extract(archive, dir, ids); err != nil {
		return Summary{}, err
	}
	s, err := Inspect(ctx, dir) // no se toca ninguna base si el respaldo esta dañado
	if err != nil {
		return s, err
	}
	if err := restoreDump(ctx, filepath.Join(dir, coreDump), coreURL); err != nil {
		return s, fmt.Errorf("restaurar el core: %w", err)
	}
	if s.Notices >= 0 && avisosURL != "" {
		if err := restoreDump(ctx, filepath.Join(dir, avisosDump), avisosURL); err != nil {
			return s, fmt.Errorf("restaurar avisos (el core ya quedó restaurado): %w", err)
		}
	}
	return s, nil
}

// restaura solo el volcado de un servicio (core o avisos) en una base, lo usa el simulacro
func RestoreOne(ctx context.Context, archive string, ids []age.Identity, which, dsn string) error {
	dir, err := os.MkdirTemp("", "edutrace-simulacro-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	dir = filepath.Join(dir, "x")
	if err := Extract(archive, dir, ids); err != nil {
		return err
	}
	name := coreDump
	if which == "avisos" {
		name = avisosDump
	}
	return restoreDump(ctx, filepath.Join(dir, name), dsn)
}

// lista los respaldos de una carpeta ordenados del mas antiguo al mas reciente
func List(destDir string) ([]string, error) {
	entries, err := os.ReadDir(destDir)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, e := range entries {
		if e.Type().IsRegular() && strings.HasPrefix(e.Name(), prefix) && (strings.HasSuffix(e.Name(), suffix) || strings.HasSuffix(e.Name(), suffix+encrypted)) { // solo archivos con nombre de respaldo
			out = append(out, filepath.Join(destDir, e.Name()))
		}
	}
	sort.Strings(out) // el nombre lleva la fecha, asi que ordenar por nombre ordena por fecha
	return out, nil
}

// borra los respaldos mas antiguos y deja solo los ultimos keep
func Prune(destDir string, keep int) ([]string, error) {
	all, err := List(destDir)
	if err != nil || keep <= 0 || len(all) <= keep { // nada que borrar
		return nil, err
	}
	old := all[:len(all)-keep] // los mas antiguos
	for _, p := range old {
		if err := os.Remove(p); err != nil {
			return nil, err
		}
	}
	return old, nil
}
