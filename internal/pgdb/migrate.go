package pgdb

import (
	"context"
	"fmt"
	"io/fs"
	"log/slog"
	"github.com/pressly/goose/v3"
	"github.com/pressly/goose/v3/lock"
)

// aplica las migraciones pendientes en la base de datos 
func (d *DB) Migrate(ctx context.Context, fsys fs.FS, dir string) (int64, error) {
	sub, err := fs.Sub(fsys, dir) // goose busca los archivos en la raiz
	if err != nil {
		return 0, err
	}
	locker, err := lock.NewPostgresSessionLocker(lock.WithLockTimeout(1, 300)) // reintenta cada segundo hasta 5 minutos
	if err != nil {
		return 0, err
	}
	p, err := goose.NewProvider(goose.DialectPostgres, d.DB, sub, goose.WithSessionLocker(locker))
	if err != nil {
		return 0, fmt.Errorf("leer migraciones: %w", err)
	}
	res, err := p.Up(ctx) // aplica las pendientes, cada una en su transaccion
	for _, r := range res {
		if r.Error == nil { // deja constancia de cada migracion nueva
			slog.Info("migracion aplicada", "archivo", r.Source.Path, "ms", r.Duration.Milliseconds())
		}
	}
	if err != nil {
		return 0, fmt.Errorf("migrar: %w", err)
	}
	return p.GetDBVersion(ctx) // version en la que quedo la base
}