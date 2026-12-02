//go:build !windows

package handler

import "syscall"

// porcentaje de disco libre en la particion de la carpeta, version Linux
func freePercent(dir string) (float64, error) {
	var st syscall.Statfs_t // datos del sistema de archivos
	if err := syscall.Statfs(dir, &st); err != nil { // pregunta al sistema operativo
		return 0, err
	}
	if st.Blocks == 0 { // evita dividir por cero
		return 0, nil
	}
	return 100 * float64(st.Bavail) / float64(st.Blocks), nil // bloques disponibles sobre bloques totales
}
