package compiler

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"sync"
)

// Directorio de trabajo del programa dentro del sandbox.
const boxDir = "/box"

// Límites del programa del estudiante (se aplican con prlimit dentro del sandbox).
const (
	runMemoryBytes = 256 << 20 // 256 MB de espacio de direcciones
	runFileBytes = 1 << 20 // no puede crear archivos de más de 1 MB
	runMaxOpenFiles = 64 // archivos abiertos a la vez
	compileMemBytes = 1 << 30 // g++ necesita más memoria que el programa
	compileFileSize = 64 << 20 // tamaño maximo del binario que genera g++
	runMaxProcs = 8 // procesos que puede crear el programa
	compileMaxProcs = 16 // procesos que puede crear g++
	runTmpBytes = 8 << 20 // 8 MB de /tmp para el programa
	compileTmpBytes = 64 << 20 // 64 MB de /tmp para g++
	sandboxOOMScore = "1000" // el sistema mata primero al sandbox si se queda sin memoria
)

// revisa una sola vez si la version de bwrap acepta la opcion --size
var bwrapHasSize = sync.OnceValue(func() bool {
	out, _ := exec.Command("bwrap", "--help").CombinedOutput() // lee la ayuda de bwrap
	return bytes.Contains(out, []byte("--size")) // si aparece --size la version lo soporta
})

// CheckSandbox verifica que las herramientas necesarias existan y funcionen.
func CheckSandbox(mode string) error {
	switch mode {
	case "none": // sin aislamiento no hay nada que revisar
		return nil
	case "bwrap": // se revisa abajo
	default:
		return fmt.Errorf("SANDBOX=%q no es válido (usa \"bwrap\" o \"none\")", mode)
	}
	for _, bin := range []string{"bwrap", "prlimit", "choom"} { // programas que necesita el sandbox
		if _, err := exec.LookPath(bin); err != nil { // busca el programa en el PATH
			return fmt.Errorf("%s no está instalado (en Arch: pacman -S bubblewrap util-linux; en Debian/Ubuntu: apt install bubblewrap util-linux)", bin)
		}
	}
	// prueba real creando un sandbox con los mismos limites que tendra el estudiante
	args := append(baseBwrapArgs(runTmpBytes), "--")
	args = append(args, prlimitArgs(runMemoryBytes, runFileBytes, 2, runMaxProcs)...)
	out, err := exec.Command("choom", append(sandboxPrefix(), append(args, "/usr/bin/sh", "-c", "/usr/bin/true; /usr/bin/true")...)...).CombinedOutput() // corre un comando vacio dentro del sandbox
	if err != nil {
		return fmt.Errorf("bwrap no puede crear el sandbox con sus límites (¿user namespaces deshabilitados?): %v: %s", err, out)
	}
	return nil
}

// entorno de choom, bwrap y prlimit: solo PATH para encontrarlos, sin las claves del servidor
// (el bwrap padre queda visible en /proc/1/environ dentro del sandbox, --clearenv solo limpia al hijo)
func sandboxEnv() []string {
	return []string{"PATH=" + os.Getenv("PATH")}
}

// indica si bwrap puede limitar el tamaño de /tmp
func TmpLimited() bool { return bwrapHasSize() }

// inicio comun del comando: prioridad de OOM con choom y luego bwrap
func sandboxPrefix() []string {
	return []string{"-n", sandboxOOMScore, "--", "bwrap"}
}

// baseBwrapArgs monta /usr en solo lectura, sin red, sin acceso a /home ni a
// otros procesos, con un /tmp vacío y sin variables de entorno del servidor.
func baseBwrapArgs(tmpBytes int) []string {
	args := []string{
		"--ro-bind", "/usr", "/usr", // programas y bibliotecas en solo lectura
		"--proc", "/proc", // /proc propio del sandbox
		"--dev", "/dev", // dispositivos minimos
	}
	if bwrapHasSize() { // limita /tmp si la version lo permite
		args = append(args, "--size", strconv.Itoa(tmpBytes))
	}
	args = append(args, "--tmpfs", "/tmp",
		"--unshare-all", // red, PID, IPC, UTS, usuario y cgroup propios
		"--die-with-parent", // si el servidor muere tambien muere el programa
		"--new-session", // evita que el programa escriba en la terminal del servidor
		"--clearenv", // borra las variables de entorno del servidor
		"--setenv", "PATH", "/usr/bin:/bin",
		"--setenv", "HOME", boxDir,
	)
	// /lib, /lib64, /bin y /sbin son symlinks a /usr en distros con usr-merge
	// (Arch, Debian 12+, Fedora); si son directorios reales, se montan tal cual.
	for _, p := range []string{"/lib", "/lib64", "/bin", "/sbin"} {
		fi, err := os.Lstat(p) // informacion de la ruta sin seguir el enlace
		if err != nil {
			continue // la ruta no existe en esta distro
		}
		if fi.Mode()&os.ModeSymlink != 0 { // es un enlace simbolico
			if target, err := os.Readlink(p); err == nil {
				args = append(args, "--symlink", target, p) // se crea el mismo enlace dentro del sandbox
			}
		} else if fi.IsDir() { // es una carpeta real
			args = append(args, "--ro-bind", p, p) // se monta en solo lectura
		}
	}
	// Algunos binarios necesitan ld.so.cache para resolver bibliotecas.
	if _, err := os.Stat("/etc/ld.so.cache"); err == nil {
		args = append(args, "--ro-bind", "/etc/ld.so.cache", "/etc/ld.so.cache")
	}
	return args
}

// arma los argumentos de prlimit con los limites de memoria, archivos, procesos y CPU
func prlimitArgs(mem, fsize, cpuSecs, procs int) []string {
	return []string{
		"prlimit",
		"--as=" + strconv.Itoa(mem), // memoria maxima
		"--fsize=" + strconv.Itoa(fsize), // tamaño maximo de archivo
		"--nofile=" + strconv.Itoa(runMaxOpenFiles), // archivos abiertos
		"--nproc=" + strconv.Itoa(procs), // procesos
		"--cpu=" + strconv.Itoa(cpuSecs), // segundos de CPU
		"--core=0", // sin volcados de memoria
		"--",
	}
}

// compileCommand devuelve el comando (nombre + args) para compilar main.cpp.
// Se ejecuta con cmd.Dir = workDir, por eso las rutas de g++ son relativas.
func (c *Compiler) compileCommand(workDir string) (string, []string) {
	gppArgs := []string{"-o", "main", "-Wall", "-Wextra", "-std=c++17", "-include", entradaHeaderName, "main.cpp"} // opciones de g++ con advertencias y la cabecera de entrada
	if c.cfg.Sandbox == "none" { // sin sandbox se llama a g++ directo
		return c.cfg.GppPath, gppArgs
	}
	cpu := int(c.cfg.CompileTimeout.Seconds()) + 1 // segundos de CPU con un margen
	args := append(sandboxPrefix(), baseBwrapArgs(compileTmpBytes)...)
	args = append(args, "--bind", workDir, boxDir, "--chdir", boxDir, "--") // g++ puede escribir en la carpeta de trabajo
	args = append(args, prlimitArgs(compileMemBytes, compileFileSize, cpu, compileMaxProcs)...)
	args = append(args, c.cfg.GppPath)
	return "choom", append(args, gppArgs...)
}

// runCommand devuelve el comando para ejecutar el binario compilado en workDir.
func (c *Compiler) runCommand(workDir string, display bool) (string, []string) {
	if c.cfg.Sandbox == "none" { // sin sandbox se ejecuta el binario directo
		return filepath.Join(workDir, "main"), nil
	}
	cpu := int(c.cfg.RunTimeout.Seconds()) + 1 // segundos de CPU con un margen
	// El directorio del estudiante se monta en solo lectura: el programa solo puede
	// escribir en su /tmp privado (tmpfs), que desaparece al terminar.
	args := append(sandboxPrefix(), baseBwrapArgs(runTmpBytes)...)
	args = append(args, "--ro-bind", workDir, boxDir, "--chdir", boxDir)
	if display { // activa el salto de linea automatico despues de leer con cin
		args = append(args, "--setenv", entradaEnvVar, "1")
	}
	args = append(args, "--")
	args = append(args, prlimitArgs(runMemoryBytes, runFileBytes, cpu, runMaxProcs)...)
	return "choom", append(args, boxDir+"/main")
	// revisa que el sandbox funcione, cumple la interfaz Runner de handler

}

func (c *Compiler) Ping(ctx context.Context) error {
		return CheckSandbox(c.cfg.Sandbox) // revisa que el sandbox pueda crear un aislamiento y compilar un programa simple
}