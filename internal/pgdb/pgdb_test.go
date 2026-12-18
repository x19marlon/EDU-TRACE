package pgdb

import "testing"

// los ? fuera de comillas se numeran, los de adentro no
func TestRebind(t *testing.T) {
	cases := map[string]string{
		`SELECT 1`: `SELECT 1`,
		`SELECT * FROM t WHERE a = ? AND b IN (?, ?)`: `SELECT * FROM t WHERE a = $1 AND b IN ($2, $3)`,
		`SELECT '¿?' , ? -- ¿esto?` + "\n" + `, ?`: `SELECT '¿?' , $1 -- ¿esto?` + "\n" + `, $2`,
		`SELECT "col?" FROM t WHERE x = ?`: `SELECT "col?" FROM t WHERE x = $1`,
	}
	for in, want := range cases {
		if got := Rebind(in); got != want {
			t.Errorf("Rebind(%q) = %q, quiero %q", in, got, want)
		}
	}
}