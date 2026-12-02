package auth

import (
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	_ "embed"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	_ "modernc.org/sqlite" // driver SQLite en Go puro (sin CGO)
)

// Role identifica el tipo de cuenta.
type Role string

// roles posibles de una cuenta
const (
	RoleStudent Role = "student" // estudiante
	RoleTeacher Role = "teacher" // profesor
	RoleMonitor Role = "monitor" // monitor de la clase
)

// indica si la cuenta aprende en la plataforma, estudiantes y monitores
func (u *User) IsLearner() bool {
	return u.Role == RoleStudent || u.Role == RoleMonitor
}

// errores de registro e inicio de sesion
var (
	ErrEmailTaken = errors.New("ya existe una cuenta con ese email") // email repetido
	ErrInvalidCredentials = errors.New("email o contraseña incorrectos") // login fallido sin decir cual de los dos fallo
)

// Activity acumula el uso de la plataforma por usuario (visible para docentes).
type Activity struct {
	Compiles int `json:"compiles"` // veces que compilo
	Feedbacks int `json:"feedbacks"` // veces que pidio retroalimentacion
	LastActiveAt time.Time `json:"last_active_at,omitempty"` // ultima actividad
}

// User es una cuenta registrada.
type User struct {
	ID string `json:"id"` // identificador aleatorio
	Name string `json:"name"` // nombre visible
	Email string `json:"email"` // email normalizado en minusculas
	Role Role `json:"role"` // rol de la cuenta
	PasswordHash string `json:"password_hash"` // hash de la contraseña, nunca la contraseña
	CreatedAt time.Time `json:"created_at"` // fecha de registro
	Activity Activity `json:"activity"` // estadisticas de uso
	RecoveryHash string `json:"-"` // hash del codigo de recuperacion
	ConsentAt *time.Time `json:"consent_at,omitempty"` // cuando acepto la politica de datos
	ConsentVersion string `json:"-"` // version de la politica que acepto
}

//go:embed schema.sql
var schemaSQL string // esquema de la base embebido en el binario

// Store guarda los datos en SQLite (dir/edutrace.db). Los adjuntos de los talleres
// siguen en disco, en dir/assignments/.
type Store struct {
	db *sql.DB // conexion a SQLite
	dir string // carpeta de datos
	ttl time.Duration // duracion de las sesiones
	retention time.Duration // tiempo que se guardan los datos de periodos cerrados
}

// OpenStore abre (o crea) la base en dir/edutrace.db. Si encuentra un edutrace.json
// del formato anterior, lo importa una sola vez.
func OpenStore(dir string, ttl time.Duration) (*Store, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil { // crea la carpeta de datos solo para el dueño
		return nil, fmt.Errorf("crear directorio de datos: %w", err)
	}
	// foreign_keys: SQLite no valida las referencias si no se activa en cada conexión.
	// WAL + busy_timeout: lecturas concurrentes y esperas en vez de "database is locked".
	// _txlock=immediate: cada transacción toma el bloqueo de escritura al empezar, así
	// dos escrituras simultáneas esperan su turno en lugar de fallar a mitad de camino.
	dsn := "file:" + filepath.Join(dir, "edutrace.db") +
		"?_pragma=foreign_keys(1)&_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)&_txlock=immediate"
	db, err := sql.Open("sqlite", dsn) // abre la base
	if err != nil {
		return nil, err
	}
	if _, err := db.Exec(schemaSQL); err != nil { // crea las tablas que falten
		db.Close()
		return nil, fmt.Errorf("crear esquema: %w", err)
	}
	s := &Store{db: db, dir: dir, ttl: ttl, retention: DefaultRetention} // almacen listo
	if err := s.upgradeSchema(); err != nil { // agrega columnas nuevas a bases viejas
		db.Close()
		return nil, fmt.Errorf("actualizar esquema: %w", err)
	}
	if err := s.importLegacyJSON(); err != nil { // importa el formato json anterior si existe
		db.Close()
		return nil, fmt.Errorf("migrar edutrace.json: %w", err)
	}
	return s, nil
}

// Close cierra la base de datos.
func (s *Store) Close() error { return s.db.Close() }

// revisa que la base responda, lo usa /api/health
func (s *Store) Ping() error {
	var one int
	return s.db.QueryRow(`SELECT 1`).Scan(&one) // consulta minima
}

// ---------- Ayudas para SQL ----------

// Ancho fijo: así el orden alfabético del TEXT coincide con el cronológico
// (RFC3339Nano recorta ceros y desordenaría ORDER BY created_at).
const timeLayout = "2006-01-02T15:04:05.000000000Z"

// convierte una fecha en el texto que se guarda en la base
func fmtTime(t time.Time) string { return t.UTC().Format(timeLayout) } // fecha a texto en UTC

// convierte el texto de la base en fecha
func parseTime(s string) time.Time {
	t, _ := time.Parse(timeLayout, s) // si el texto esta mal queda en cero
	return t
}

// fmtTimePtr devuelve NULL para una fecha ausente o en cero.
func fmtTimePtr(t *time.Time) any {
	if t == nil || t.IsZero() { // sin fecha
		return nil
	}
	return fmtTime(*t)
}

// convierte una fecha que puede ser NULL en un puntero
func timePtr(ns sql.NullString) *time.Time {
	if !ns.Valid { // es NULL
		return nil
	}
	t := parseTime(ns.String)
	return &t
}

// convierte un numero que puede ser NULL en un puntero
func floatPtr(n sql.NullFloat64) *float64 {
	if !n.Valid { // es NULL
		return nil
	}
	v := n.Float64
	return &v
}

// floatArg convierte *float64 en un valor para SQL (NULL si es nil).
func floatArg(f *float64) any {
	if f == nil { // sin valor
		return nil
	}
	return *f
}

// indica si el error es por un valor repetido en una columna UNIQUE
func isUnique(err error) bool {
	return err != nil && strings.Contains(err.Error(), "UNIQUE constraint failed")
}

// scanner lo cumplen *sql.Row y *sql.Rows.
type scanner interface {
	Scan(dest ...any) error
}

// querier lo cumplen *sql.DB y *sql.Tx: así una consulta sirve dentro y fuera de una transacción.
type querier interface {
	QueryRow(query string, args ...any) *sql.Row
	Query(query string, args ...any) (*sql.Rows, error)
	Exec(query string, args ...any) (sql.Result, error)
}

// email en minusculas y sin espacios
func normalizeEmail(email string) string {
	return strings.ToLower(strings.TrimSpace(email))
}

// genera n bytes aleatorios seguros en hexadecimal
func randomHex(n int) (string, error) {
	b := make([]byte, n) // espacio para los bytes
	if _, err := rand.Read(b); err != nil { // llena con bytes aleatorios del sistema
		return "", err
	}
	return hex.EncodeToString(b), nil
}

// hash SHA-256 de un token, en la base solo se guarda el hash
func hashToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// ---------- Usuarios y sesiones ----------

const userCols = `u.id, u.name, u.email, u.role, u.password_hash, u.created_at, u.compiles, u.feedbacks, u.last_active_at, u.recovery_hash, u.consent_at, u.consent_version` // columnas de un usuario en el orden que lee scanUser

// lee una fila de usuario
func scanUser(sc scanner) (*User, error) {
	var u User
	var created string // fecha de registro en texto
	var lastActive, consent sql.NullString // fechas que pueden ser NULL
	if err := sc.Scan(&u.ID, &u.Name, &u.Email, &u.Role, &u.PasswordHash, &created,
		&u.Activity.Compiles, &u.Activity.Feedbacks, &lastActive, &u.RecoveryHash, &consent, &u.ConsentVersion); err != nil {
		return nil, err
	}
	u.ConsentAt = timePtr(consent) // fecha del consentimiento
	u.CreatedAt = parseTime(created) // fecha de registro
	if t := timePtr(lastActive); t != nil { // ultima actividad si existe
		u.Activity.LastActiveAt = *t
	}
	return &u, nil
}

// CreateUser registra una cuenta nueva. El email único lo garantiza la base (UNIQUE).
func (s *Store) CreateUser(name, email, password string, role Role) (*User, error) {
	email = normalizeEmail(email) // email en minusculas
	hash, err := HashPassword(password) // hash de la contraseña
	if err != nil {
		return nil, err
	}
	id, err := randomHex(12) // identificador aleatorio de 24 caracteres
	if err != nil {
		return nil, err
	}
	u := &User{
		ID: id,
		Name: strings.TrimSpace(name), // nombre sin espacios sobrantes
		Email: email,
		Role: role,
		PasswordHash: hash,
		CreatedAt: time.Now().UTC(),
	}
	_, err = s.db.Exec(`INSERT INTO users (id, name, email, role, password_hash, created_at)
		VALUES (?, ?, ?, ?, ?, ?)`, u.ID, u.Name, u.Email, u.Role, u.PasswordHash, fmtTime(u.CreatedAt))
	if isUnique(err) { // el email ya existe
		return nil, ErrEmailTaken
	}
	if err != nil {
		return nil, err
	}
	return u, nil
}

// Authenticate verifica email y contraseña.
func (s *Store) Authenticate(email, password string) (*User, error) {
	u, err := scanUser(s.db.QueryRow(`SELECT `+userCols+` FROM users u WHERE u.email = ?`, normalizeEmail(email))) // busca la cuenta por email
	if errors.Is(err, sql.ErrNoRows) { // no existe la cuenta
		CheckPassword(password, dummyHash) // mismo coste que un login real
		return nil, ErrInvalidCredentials
	}
	if err != nil {
		return nil, err
	}
	if !CheckPassword(password, u.PasswordHash) { // contraseña incorrecta
		return nil, ErrInvalidCredentials
	}
	return u, nil
}

// CreateSession devuelve un token opaco nuevo para el usuario (en la base solo se guarda su hash).
func (s *Store) CreateSession(userID string) (string, time.Time, error) {
	token, err := randomHex(32) // token aleatorio de 64 caracteres
	if err != nil {
		return "", time.Time{}, err
	}
	now := time.Now().UTC() // hora actual
	expires := now.Add(s.ttl) // cuando vence la sesion

	// Limpieza de sesiones vencidas: no es crítica, por eso se ignora su error.
	_, _ = s.db.Exec(`DELETE FROM sessions WHERE expires_at < ?`, fmtTime(now))
	if _, err := s.db.Exec(`INSERT INTO sessions (token_hash, user_id, expires_at) VALUES (?, ?, ?)`, // guarda la sesion con el hash del token
		hashToken(token), userID, fmtTime(expires)); err != nil {
		return "", time.Time{}, err
	}
	_, _ = s.db.Exec(`UPDATE users SET last_active_at = ? WHERE id = ?`, fmtTime(now), userID) // marca la actividad
	return token, expires, nil // el token en claro solo lo recibe el navegador
}

// UserForSession resuelve el usuario de un token válido y no expirado.
func (s *Store) UserForSession(token string) (*User, bool) {
	if token == "" { // sin cookie no hay sesion
		return nil, false
	}
	u, err := scanUser(s.db.QueryRow(`SELECT `+userCols+`
		FROM sessions se JOIN users u ON u.id = se.user_id
		WHERE se.token_hash = ? AND se.expires_at > ?`, hashToken(token), fmtTime(time.Now()))) // sesion con ese hash y sin vencer
	if err != nil { // no hay sesion valida
		return nil, false
	}
	return u, true
}

// DeleteSession invalida un token (logout).
func (s *Store) DeleteSession(token string) error {
	_, err := s.db.Exec(`DELETE FROM sessions WHERE token_hash = ?`, hashToken(token)) // borra la sesion
	return err
}

// RecordCompile / RecordFeedback actualizan las estadísticas de actividad.
func (s *Store) RecordCompile(userID string) {
	_, _ = s.db.Exec(`UPDATE users SET compiles = compiles + 1, last_active_at = ? WHERE id = ?`, // suma una compilacion
		fmtTime(time.Now()), userID)
}

// suma una peticion de retroalimentacion
func (s *Store) RecordFeedback(userID string) {
	_, _ = s.db.Exec(`UPDATE users SET feedbacks = feedbacks + 1, last_active_at = ? WHERE id = ?`, // suma una retroalimentacion
		fmtTime(time.Now()), userID)
}
