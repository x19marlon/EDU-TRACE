// Package mudanza copia una sola vez los datos de las bases SQLite (antes de la fase 1)
// a PostgreSQL: tabla por tabla en el orden de las llaves foraneas, convirtiendo los tipos,
// ajustando las secuencias y comparando los conteos, todo en una transaccion
package mudanza

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"sort"
	"strings"
	"time"
	"github.com/marlon/edu-trace/internal/pgdb"
	_ "modernc.org/sqlite"
)

// conteo de una tabla en las dos bases
type Count struct {
	Table string // nombre de la tabla
	SQLite int64 // filas en el origen
	Postgres int64 // filas en el destino
}

// error cuando la base destino ya tiene datos
var ErrNotEmpty = errors.New("la base destino ya tiene datos")

// abre una base SQLite en solo lectura, lee tambien lo que quedo en el archivo -wal
func OpenSQLite(path string) (*sql.DB, error) {
	if _, err := os.Stat(path); err != nil { // la base debe existir
		return nil, err
	}
	db, err := sql.Open("sqlite", "file:"+path+"?mode=ro&_pragma=busy_timeout(5000)")
	if err != nil {
		return nil, err
	}
	if err := db.Ping(); err != nil {
		db.Close()
		return nil, err
	}
	return db, nil
}

// copia todas las tablas de src a dst. dst debe tener ya el esquema (migraciones aplicadas).
// con replace vacia antes las tablas del destino, si no deben estar vacias.
// si commit es false todo se deshace al final (ensayo); con commit el cambio es todo o nada
func Copy(ctx context.Context, src *sql.DB, dst *pgdb.DB, replace, commit bool) ([]Count, error) {
	if err := checkForeignKeys(src); err != nil { // datos rotos en el origen no se pasan
		return nil, err
	}
	tables, err := sqliteTables(src) // tablas del origen
	if err != nil {
		return nil, err
	}
	types, err := pgColumns(ctx, dst) // tipos de cada columna en el destino
	if err != nil {
		return nil, err
	}
	for _, t := range tables { // toda tabla del origen debe existir en el destino
		if types[t] == nil {
			return nil, fmt.Errorf("la tabla %s no existe en PostgreSQL", t)
		}
	}
	order, err := fkOrder(ctx, dst, tables) // primero las tablas de las que dependen otras
	if err != nil {
		return nil, err
	}
	tx, err := dst.BeginTx(ctx, nil) // todo o nada
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if replace { // vacia el destino dentro de la misma transaccion, si algo falla vuelve todo
		var all []string
		for t := range types {
			if t != "goose_db_version" { // la version del esquema se conserva
				all = append(all, quote(t))
			}
		}
		if _, err := tx.Exec(`TRUNCATE ` + strings.Join(all, ", ") + ` RESTART IDENTITY`); err != nil {
			return nil, fmt.Errorf("vaciar el destino: %w", err)
		}
	}
	for _, t := range order { // revisa que el destino este vacio
		var n int64
		if err := tx.QueryRow(`SELECT count(*) FROM ` + quote(t)).Scan(&n); err != nil {
			return nil, err
		}
		if n > 0 {
			return nil, fmt.Errorf("%w: %s tiene %d filas (usa -reemplazar para vaciarla antes)", ErrNotEmpty, t, n)
		}
	}
	counts := []Count{} // conteos para el informe
	for _, t := range order {
		n, err := copyTable(src, tx, t, types[t])
		if err != nil {
			return nil, fmt.Errorf("copiar %s: %w", t, err)
		}
		c := Count{Table: t, SQLite: n}
		if err := tx.QueryRow(`SELECT count(*) FROM ` + quote(t)).Scan(&c.Postgres); err != nil {
			return nil, err
		}
		if c.Postgres != c.SQLite { // nunca deberia pasar, pero si pasa no se confirma nada
			return nil, fmt.Errorf("%s: %d filas en SQLite y %d en PostgreSQL", t, c.SQLite, c.Postgres)
		}
		counts = append(counts, c)
	}
	if err := fixSequences(tx, types); err != nil { // los ids nuevos siguen despues del mayor copiado
		return nil, err
	}
	if commit {
		return counts, tx.Commit()
	}
	return counts, nil // ensayo: el defer deshace todo
}

// revisa que el origen no tenga filas que apunten a otras que ya no existen
func checkForeignKeys(src *sql.DB) error {
	rows, err := src.Query(`PRAGMA foreign_key_check`)
	if err != nil {
		return err
	}
	defer rows.Close()
	var bad []string // tablas con filas huerfanas
	for rows.Next() {
		var table, parent string
		var rowid, fk sql.NullInt64
		if err := rows.Scan(&table, &rowid, &parent, &fk); err != nil {
			return err
		}
		bad = append(bad, fmt.Sprintf("%s fila %d -> %s", table, rowid.Int64, parent))
	}
	if len(bad) > 0 {
		return fmt.Errorf("SQLite tiene %d filas con llaves foraneas rotas: %s", len(bad), strings.Join(bad, "; "))
	}
	return rows.Err()
}

// tablas del origen, sin las internas de SQLite
func sqliteTables(src *sql.DB) ([]string, error) {
	rows, err := src.Query(`SELECT name FROM sqlite_master WHERE type = 'table' AND name NOT LIKE 'sqlite_%' ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		out = append(out, name)
	}
	return out, rows.Err()
}

// columna del destino con su tipo y si es identidad
type column struct {
	kind string // tipo en PostgreSQL
	identity bool // GENERATED ... AS IDENTITY
}

// columnas de cada tabla del destino
func pgColumns(ctx context.Context, dst *pgdb.DB) (map[string]map[string]column, error) {
	rows, err := dst.QueryContext(ctx, `SELECT table_name, column_name, data_type, is_identity FROM information_schema.columns
		WHERE table_schema = 'public' AND table_name IN (SELECT table_name FROM information_schema.tables WHERE table_schema = 'public' AND table_type = 'BASE TABLE')`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]map[string]column{}
	for rows.Next() {
		var table, name, kind, identity string
		if err := rows.Scan(&table, &name, &kind, &identity); err != nil {
			return nil, err
		}
		if out[table] == nil {
			out[table] = map[string]column{}
		}
		out[table][name] = column{kind: kind, identity: identity == "YES"}
	}
	return out, rows.Err()
}

// ordena las tablas para que cada una vaya despues de las que referencia
func fkOrder(ctx context.Context, dst *pgdb.DB, tables []string) ([]string, error) {
	rows, err := dst.QueryContext(ctx, `SELECT conrelid::regclass::text, confrelid::regclass::text FROM pg_constraint
		WHERE contype = 'f' AND connamespace = 'public'::regnamespace`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	wanted := map[string]bool{} // solo las tablas que se copian
	for _, t := range tables {
		wanted[t] = true
	}
	deps := map[string]map[string]bool{} // tabla -> tablas que referencia
	for rows.Next() {
		var child, parent string
		if err := rows.Scan(&child, &parent); err != nil {
			return nil, err
		}
		if wanted[child] && wanted[parent] && child != parent {
			if deps[child] == nil {
				deps[child] = map[string]bool{}
			}
			deps[child][parent] = true
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	var order []string
	done := map[string]bool{}
	for len(order) < len(tables) { // en cada vuelta agrega las que ya tienen sus padres copiados
		var ready []string
		for _, t := range tables {
			if done[t] {
				continue
			}
			ok := true
			for p := range deps[t] {
				ok = ok && done[p]
			}
			if ok {
				ready = append(ready, t)
			}
		}
		if len(ready) == 0 { // ciclo, no deberia pasar con este esquema
			return nil, errors.New("las llaves foraneas forman un ciclo")
		}
		sort.Strings(ready) // orden estable
		for _, t := range ready {
			done[t] = true
		}
		order = append(order, ready...)
	}
	return order, nil
}

// copia una tabla fila por fila y devuelve cuantas copio
func copyTable(src *sql.DB, tx *pgdb.Tx, table string, types map[string]column) (int64, error) {
	cols, err := sqliteColumns(src, table)
	if err != nil {
		return 0, err
	}
	for _, c := range cols { // cada columna debe existir en el destino
		if _, ok := types[c]; !ok {
			return 0, fmt.Errorf("la columna %s no existe en PostgreSQL", c)
		}
	}
	quoted := make([]string, len(cols))
	for i, c := range cols {
		quoted[i] = quote(c)
	}
	rows, err := src.Query(`SELECT ` + strings.Join(quoted, ", ") + ` FROM ` + quote(table))
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	insert := `INSERT INTO ` + quote(table) + ` (` + strings.Join(quoted, ", ") + `) VALUES (?` + strings.Repeat(", ?", len(cols)-1) + `)`
	vals := make([]any, len(cols)) // valores de la fila
	ptrs := make([]any, len(cols))
	for i := range vals {
		ptrs[i] = &vals[i]
	}
	var n int64
	for rows.Next() {
		if err := rows.Scan(ptrs...); err != nil {
			return n, err
		}
		args := make([]any, len(cols))
		for i, c := range cols {
			v, err := convert(vals[i], types[c].kind)
			if err != nil {
				return n, fmt.Errorf("fila %d, columna %s: %w", n+1, c, err)
			}
			args[i] = v
		}
		if _, err := tx.Exec(insert, args...); err != nil {
			return n, fmt.Errorf("fila %d: %w", n+1, err)
		}
		n++
	}
	return n, rows.Err()
}

// columnas de una tabla del origen
func sqliteColumns(src *sql.DB, table string) ([]string, error) {
	rows, err := src.Query(`SELECT name FROM pragma_table_info(?) ORDER BY cid`, table)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		out = append(out, name)
	}
	return out, rows.Err()
}

// convierte un valor de SQLite al tipo de la columna de PostgreSQL
func convert(v any, kind string) (any, error) {
	if v == nil {
		return nil, nil
	}
	switch kind {
	case "boolean": // SQLite guardaba 0 y 1
		n, ok := v.(int64)
		if !ok {
			return nil, fmt.Errorf("se esperaba 0 o 1 y vino %T %v", v, v)
		}
		return n != 0, nil
	case "timestamp with time zone": // SQLite guardaba texto en UTC
		s, ok := v.(string)
		if !ok {
			return nil, fmt.Errorf("se esperaba una fecha en texto y vino %T %v", v, v)
		}
		t, err := time.Parse(time.RFC3339Nano, s)
		if err != nil {
			return nil, fmt.Errorf("fecha invalida %q", s)
		}
		return t.UTC(), nil
	case "double precision":
		switch n := v.(type) {
		case int64:
			return float64(n), nil
		case float64:
			return n, nil
		}
		return nil, fmt.Errorf("se esperaba un numero y vino %T %v", v, v)
	case "bigint", "integer":
		if _, ok := v.(int64); !ok {
			return nil, fmt.Errorf("se esperaba un entero y vino %T %v", v, v)
		}
		return v, nil
	case "text":
		var s string
		switch x := v.(type) {
		case string:
			s = x
		case []byte:
			s = string(x)
		default:
			return nil, fmt.Errorf("se esperaba texto y vino %T %v", v, v)
		}
		if strings.ContainsRune(s, 0) { // PostgreSQL no acepta el caracter nulo en un texto
			return nil, errors.New("el texto tiene un caracter nulo (\\0)")
		}
		return s, nil
	}
	return v, nil
}

// deja cada secuencia de identidad despues del mayor id copiado
func fixSequences(tx *pgdb.Tx, types map[string]map[string]column) error {
	for table, cols := range types {
		for name, c := range cols {
			if !c.identity {
				continue
			}
			if _, err := tx.Exec(`SELECT setval(pg_get_serial_sequence(?, ?), max(`+quote(name)+`)) FROM `+quote(table)+` HAVING max(`+quote(name)+`) IS NOT NULL`,
				table, name); err != nil {
				return fmt.Errorf("secuencia de %s.%s: %w", table, name, err)
			}
		}
	}
	return nil
}

// nombre entre comillas dobles para usarlo en SQL
func quote(name string) string { return `"` + strings.ReplaceAll(name, `"`, `""`) + `"` }
