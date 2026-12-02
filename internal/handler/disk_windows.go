package handler

import (
	"syscall"
	"unsafe"
)

var getDiskFreeSpaceEx = syscall.NewLazyDLL("kernel32.dll").NewProc("GetDiskFreeSpaceExW") // funcion de Windows que da el espacio libre

// porcentaje de disco libre de la carpeta, version Windows
func freePercent(dir string) (float64, error) {
	path, err := syscall.UTF16PtrFromString(dir) // Windows recibe la ruta en UTF-16
	if err != nil {
		return 0, err
	}
	var available, total, free uint64 // bytes disponibles, totales y libres
	ok, _, callErr := getDiskFreeSpaceEx.Call( // llama a la funcion de Windows
		uintptr(unsafe.Pointer(path)),
		uintptr(unsafe.Pointer(&available)),
		uintptr(unsafe.Pointer(&total)),
		uintptr(unsafe.Pointer(&free)),
	)
	if ok == 0 { // la llamada fallo
		return 0, callErr
	}
	if total == 0 { // evita dividir por cero
		return 0, nil
	}
	return 100 * float64(available) / float64(total), nil // disponible sobre total
}
