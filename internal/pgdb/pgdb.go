package pgdb


import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
	"github.com/jackc/pgx/v5/pgconn"
	_ "github.com/jackc/pgx/v5/stdlib" // registra el pgx en database/sql
)

// codigos de error de PostgreSQL que el codigo revisa
const (
	codeUnique = "23505" // valor repetido en una columna unica
	codeForeignKey = "23503" // referencia a una fila que no existe
)

// conexion a PostgreSQL 
type DB struct {
	*sql.DB // conexion de database/sql
}

// transaccion que tambien traduce los ?
type Tx struct {
	*sql.Tx // transaccion de database/sql
}

// abre la base del dsn y revisa que responda
func Open(dsn string) (*DB, error) {
	if dsn == "" { // sin direccion no hay base
		return nil, errors.New("falta la direccion de PostgreSQL ")
	}
	db, err := sql.Open("pgx", dsn) // solo prepara el pool
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(10) // maximas conexiones abiertas
	db.SetMaxIdleConns(5) // conexiones que quedan abiertas esperando
	db.SetConnMaxIdleTime(5 * time.Minute) // cierra las que llevan rato sin uso
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second) // tiempo de cancelacion
	defer cancel()
	if err := db.PingContext(ctx); err != nil { // primera conexion real
		db.Close()
		return nil, fmt.Errorf("conexion a PostgreSQL, %w", err)
	}
	return &DB{DB: db}, nil
}

// Rebind cambia cada ? por $1, $2...(notacion PSQL) sin tocar los ? que estan dentro de textos entre comillas
func Rebind(q string) string {
	if !strings.Contains(q, "?") { // nada que cambiar
		return q
	}
	var b strings.Builder // consulta traducida
	b.Grow(len(q) + 16)
	n := 0 // numero del siguiente parametro
	var quote byte // comilla abierta, 0 si no hay
	for i := 0; i < len(q); i++ {
		c := q[i]
		switch {
		case quote != 0: // dentro de un texto, se copia tal cual
			if c == quote {
				quote = 0
			}
		case c == '\'' || c == '"': // empieza un texto o un nombre entre comillas
			quote = c
		case c == '-' && i+1 < len(q) && q[i+1] == '-': // comentario hasta el fin de la linea
			end := strings.IndexByte(q[i:], '\n')
			if end < 0 {
				end = len(q) - i
			}
			b.WriteString(q[i : i+end])
			i += end - 1
			continue
		case c == '?': // parametro
			n++
			b.WriteByte('$')
			b.WriteString(strconv.Itoa(n))
			continue
		}
		b.WriteByte(c)
	}
	return b.String()
}

// consultas sin contexto, igual que database/sql pero con ? traducidos
func (d *DB) Exec(q string, args ...any) (sql.Result, error) { return d.DB.Exec(Rebind(q), args...) }
func (d *DB) Query(q string, args ...any) (*sql.Rows, error) { return d.DB.Query(Rebind(q), args...) }
func (d *DB) QueryRow(q string, args ...any) *sql.Row { return d.DB.QueryRow(Rebind(q), args...) }

// consultas con contexto, se cancelan si el usuario se va
func (d *DB) ExecContext(ctx context.Context, q string, args ...any) (sql.Result, error) {
	return d.DB.ExecContext(ctx, Rebind(q), args...)
}
func (d *DB) QueryContext(ctx context.Context, q string, args ...any) (*sql.Rows, error) {
	return d.DB.QueryContext(ctx, Rebind(q), args...)
}
func (d *DB) QueryRowContext(ctx context.Context, q string, args ...any) *sql.Row {
	return d.DB.QueryRowContext(ctx, Rebind(q), args...)
}

// abre una transaccion que tambien traduce los ?
func (d *DB) Begin() (*Tx, error) { return d.BeginTx(context.Background(), nil) }
func (d *DB) BeginTx(ctx context.Context, opts *sql.TxOptions) (*Tx, error) {
	tx, err := d.DB.BeginTx(ctx, opts)
	if err != nil {
		return nil, err
	}
	return &Tx{Tx: tx}, nil
}

// las mismas consultas dentro de la transaccion
func (t *Tx) Exec(q string, args ...any) (sql.Result, error) { return t.Tx.Exec(Rebind(q), args...) }
func (t *Tx) Query(q string, args ...any) (*sql.Rows, error) { return t.Tx.Query(Rebind(q), args...) }
func (t *Tx) QueryRow(q string, args ...any) *sql.Row { return t.Tx.QueryRow(Rebind(q), args...) }
func (t *Tx) ExecContext(ctx context.Context, q string, args ...any) (sql.Result, error) {
	return t.Tx.ExecContext(ctx, Rebind(q), args...)
}
func (t *Tx) QueryContext(ctx context.Context, q string, args ...any) (*sql.Rows, error) {
	return t.Tx.QueryContext(ctx, Rebind(q), args...)
}
func (t *Tx) QueryRowContext(ctx context.Context, q string, args ...any) *sql.Row {
	return t.Tx.QueryRowContext(ctx, Rebind(q), args...)
}

// indica si el error es por un valor repetido en una columna UNIQUE
func IsUnique(err error) bool { return hasCode(err, codeUnique) }

// indica si el error es por una referencia a una fila que no existe
func IsForeignKey(err error) bool { return hasCode(err, codeForeignKey) }

// revisa el codigo SQLSTATE del error de PostgreSQL
func hasCode(err error, code string) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == code
}
// corre fn solo si ninguna otra replica esta corriendo la tarea name, y dice si la corrio.
// el candado de sesion vive en una conexion propia y se suelta al terminar fn o si el proceso muere
func (d *DB) Exclusive(ctx context.Context, name string, fn func()) (bool, error) {
	conn, err := d.DB.Conn(ctx) // conexion fija, el candado es de la sesion
	if err != nil {
		return false, err
	}
	defer conn.Close()
	var got bool
	if err := conn.QueryRowContext(ctx, `SELECT pg_try_advisory_lock(hashtext($1))`, "edutrace:"+name).Scan(&got); err != nil {
		return false, err
	}
	if !got { // otra replica la tiene
		return false, nil
	}
	defer conn.ExecContext(context.Background(), `SELECT pg_advisory_unlock(hashtext($1))`, "edutrace:"+name) // suelta aunque se cancele ctx
	fn()
	return true, nil
}
