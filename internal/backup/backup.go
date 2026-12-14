package backup

import (
	"archive/tar"
	"compress/gzip"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
	"filippo.io/age"
	_ "modernc.org/sqlite"
)

// nombres de archivos y carpetas que se usan en los respaldos
const (
	dbName = "edutrace.db" // base de datos que se respalda
	filesDir = "assignments" // carpeta de los adjuntos de los talleres
	prefix = "edutrace-" // inicio del nombre de cada respaldo
	suffix = ".tar.gz" // respaldo comprimido
	encrypted = ".age" // extension extra si esta cifrado
	avisosName = "avisos.db" // base del servicio de avisos, va en el mismo respaldo si existe
)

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
	Files int // adjuntos registrados
	MissingFiles int // adjuntos registrados que no estan en disco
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

// crea un respaldo de la base y los adjuntos, lo verifica y si hay claves lo cifra
func Create(dataDir, avisosDir, destDir string, now time.Time, recipients []age.Recipient) (string, Summary, error) {
	if _, err := os.Stat(filepath.Join(dataDir, dbName)); err != nil { // revisa que exista la base
		return "", Summary{}, fmt.Errorf("no encuentro la base: %w", err)
	}
	if err := os.MkdirAll(destDir, 0o700); err != nil { // crea la carpeta de respaldos
		return "", Summary{}, err
	}
	work, err := os.MkdirTemp(destDir, ".respaldo-") // carpeta temporal de trabajo
	if err != nil {
		return "", Summary{}, err
	}
	defer os.RemoveAll(work) // borra la carpeta temporal al terminar
	avisosSnap := "" // vacio si no hay servicio de avisos
	if avisosDir != "" {
		if _, err := os.Stat(filepath.Join(avisosDir, avisosName)); err == nil { // solo si la base existe
			avisosSnap = filepath.Join(work, avisosName)
			if err := snapshotDB(filepath.Join(avisosDir, avisosName), avisosSnap); err != nil {
				return "", Summary{}, fmt.Errorf("copiar la base de avisos: %w", err)
			}
		}
	}
	// copia consistente de la base aunque el servidor este escribiendo
	snapshot := filepath.Join(work, dbName)
	if err := snapshotDB(filepath.Join(dataDir, dbName), snapshot); err != nil {
		return "", Summary{}, fmt.Errorf("copiar la base: %w", err)
	}
	// empaquetado y verificacion
	name := filepath.Join(destDir, prefix+now.Format("20060102-150405")+suffix) // nombre con fecha y hora
	tmp := filepath.Join(work, "respaldo"+suffix)
	if err := writeArchive(tmp, snapshot, avisosSnap, filepath.Join(dataDir, filesDir)); err != nil { // comprime las bases y los adjuntos
		return "", Summary{}, err
	}
	summary, err := Verify(tmp, nil) // extrae y revisa antes de darlo por bueno
	if err != nil {
		return "", Summary{}, fmt.Errorf("el respaldo no pasó la verificación: %w", err)
	}
	if len(recipients) > 0 { // hay clave publica, se cifra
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
	return name, summary, nil
}

// copia una base SQLite a otro archivo aunque el servicio este escribiendo
func snapshotDB(src, dst string) error {
	db, err := sql.Open("sqlite", "file:"+src+"?mode=ro&_pragma=busy_timeout(10000)") // abre en solo lectura
	if err != nil {
		return err
	}
	defer db.Close()
	_, err = db.Exec(`VACUUM INTO ?`, dst) // SQLite copia la base completa a otro archivo
	return err
}

// escribe un tar.gz con la copia de la base, la de avisos si hay y la carpeta de adjuntos
func writeArchive(path, snapshot, avisosSnap, files string) error {
	out, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	gz := gzip.NewWriter(out) // compresion
	tw := tar.NewWriter(gz) // empaquetado
	err = addFile(tw, snapshot, dbName) // primero la base
	if err == nil && avisosSnap != "" { // la base de avisos si se respaldo
		err = addFile(tw, avisosSnap, avisosName)
	}
	if err == nil {
		err = filepath.WalkDir(files, func(p string, d fs.DirEntry, err error) error { // recorre los adjuntos
			if errors.Is(err, fs.ErrNotExist) && p == files { // todavia no hay adjuntos
				return filepath.SkipDir
			}
			if err != nil || !d.Type().IsRegular() { // salta carpetas y enlaces
				return err
			}
			rel, err := filepath.Rel(filepath.Dir(files), p) // ruta relativa dentro del respaldo
			if err != nil {
				return err
			}
			return addFile(tw, p, filepath.ToSlash(rel))
		})
	}
	for _, c := range []io.Closer{tw, gz, out} { // cierra en orden tar, gzip y archivo
		if cerr := c.Close(); err == nil {
			err = cerr
		}
	}
	return err
}

// agrega un archivo al tar con el nombre indicado
func addFile(tw *tar.Writer, path, name string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	st, err := f.Stat() // tamaño y fecha del archivo
	if err != nil {
		return err
	}
	if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o600, Size: st.Size(), ModTime: st.ModTime(), Typeflag: tar.TypeReg}); err != nil { // encabezado del archivo en el tar
		return err
	}
	_, err = io.Copy(tw, f) // contenido del archivo
	return err
}

// valida que una ruta del respaldo no salga de la carpeta destino y sea un archivo esperado
func safeName(name string) (string, error) {
	clean := filepath.Clean(filepath.FromSlash(name)) // ruta normalizada
	if name == "" || filepath.IsAbs(clean) || clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) { // evita rutas absolutas o con .. para escribir fuera
		return "", fmt.Errorf("ruta no permitida en el respaldo: %q", name)
	}
	if clean != dbName && clean != avisosName && !strings.HasPrefix(clean, filesDir+string(filepath.Separator)) { // solo las bases y los adjuntos
		return "", fmt.Errorf("archivo inesperado en el respaldo: %q", name)
	}
	return clean, nil
}

// extrae un respaldo en una carpeta nueva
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
	tr := tar.NewReader(gz) // lee los archivos del tar
	for {
		h, err := tr.Next() // siguiente archivo
		if err == io.EOF { // ya no hay mas archivos
			break
		}
		if err != nil {
			return err
		}
		if h.Typeflag != tar.TypeReg { // rechaza enlaces y archivos especiales
			return fmt.Errorf("el respaldo solo debe tener archivos normales: %q", h.Name)
		}
		name, err := safeName(h.Name) // valida la ruta
		if err != nil {
			return err
		}
		target := filepath.Join(dir, name) // ruta final del archivo
		if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
			return err
		}
		out, err := os.OpenFile(target, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err != nil {
			return err
		}
		_, err = io.Copy(out, tr) // escribe el contenido
		if cerr := out.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			return err
		}
	}
	if _, err := os.Stat(filepath.Join(dir, dbName)); err != nil { // el respaldo debe traer la base
		return fmt.Errorf("el respaldo no tiene la base de datos: %w", err)
	}
	return nil
}

// revisa la integridad de la base de una carpeta y cuenta lo que contiene
func Inspect(dataDir string) (Summary, error) {
	s := Summary{Notices: -1} // sin base de avisos hasta que se encuentre
	if err := inspectAvisos(filepath.Join(dataDir, avisosName), &s); err != nil {
		return s, err
	}
	db, err := sql.Open("sqlite", "file:"+filepath.Join(dataDir, dbName)+"?mode=ro") // abre en solo lectura
	if err != nil {
		return s, err
	}
	defer db.Close()
	var check string
	if err := db.QueryRow(`PRAGMA integrity_check`).Scan(&check); err != nil { // SQLite revisa que la base no este dañada
		return s, fmt.Errorf("revisar la base: %w", err)
	}
	if check != "ok" {
		return s, fmt.Errorf("la base está dañada: %s", check)
	}
	if err := db.QueryRow(`SELECT (SELECT COUNT(*) FROM users), (SELECT COUNT(*) FROM courses), (SELECT COUNT(*) FROM submissions)`).
		Scan(&s.Users, &s.Courses, &s.Submissions); err != nil { // cuenta usuarios, materias y entregas
		return s, err
	}
	rows, err := db.Query(`SELECT assignment_id, id FROM assignment_files`) // adjuntos registrados en la base
	if err != nil {
		return s, err
	}
	defer rows.Close()
	for rows.Next() {
		var assignment, id string
		if err := rows.Scan(&assignment, &id); err != nil {
			return s, err
		}
		s.Files++
		if _, err := os.Stat(filepath.Join(dataDir, filesDir, assignment, id)); err != nil { // el adjunto no esta en disco
			s.MissingFiles++
		}
	}
	return s, rows.Err()
}

// revisa la base de avisos si existe y cuenta sus avisos
func inspectAvisos(path string, s *Summary) error {
	if _, err := os.Stat(path); err != nil { // el respaldo no trae avisos
		return nil
	}
	db, err := sql.Open("sqlite", "file:"+path+"?mode=ro")
	if err != nil {
		return err
	}
	defer db.Close()
	var check string
	if err := db.QueryRow(`PRAGMA integrity_check`).Scan(&check); err != nil || check != "ok" { // SQLite revisa que la base no este dañada
		return fmt.Errorf("la base de avisos está dañada: %v %s", err, check)
	}
	return db.QueryRow(`SELECT COUNT(*) FROM notifications`).Scan(&s.Notices)
}

// extrae un respaldo en una carpeta temporal y revisa que este completo
func Verify(archive string, ids []age.Identity) (Summary, error) {
	work, err := os.MkdirTemp("", "edutrace-verificar-") // carpeta temporal
	if err != nil {
		return Summary{}, err
	}
	defer os.RemoveAll(work) // se borra al terminar
	dir := filepath.Join(work, "datos")
	if err := Extract(archive, dir, ids); err != nil {
		return Summary{}, err
	}
	s, err := Inspect(dir) // revisa la base extraida
	if err == nil && s.MissingFiles > 0 { // faltan adjuntos
		err = fmt.Errorf("faltan %d de %d archivos de talleres", s.MissingFiles, s.Files)
	}
	return s, err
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
