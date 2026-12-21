package compiler

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"
	"github.com/marlon/edu-trace/internal/config"
	"github.com/marlon/edu-trace/internal/cpperrors"
	"github.com/marlon/edu-trace/internal/model"
)

// Compiler handles C++ compilation and execution.
type Compiler struct {
	cfg *config.Config
	slots chan struct{}
}

const slotWait = 60 * time.Second

// New creates a Compiler with the given configuration with CPU
func New(cfg *config.Config) *Compiler {
	n := cfg.MaxSandboxes
	if n <= 0 {
		n = runtime.NumCPU()
	}
	return &Compiler{cfg: cfg, slots: make(chan struct{}, n)} // semaphore for compilations and max scenarios of compilation
}

// Compile compiles and runs C++ source code in a temporary sandbox.
func (c *Compiler) Compile(ctx context.Context, sourceCode string, stdin string) *model.CompileResult {
	return c.CompileAndTest(ctx, sourceCode, stdin, nil)
}

func (c *Compiler) CompileAndTest(ctx context.Context, sourceCode string, stdin string, tests []model.TestCase) *model.CompileResult {
	result := &model.CompileResult{} // estructura donde se guarda el resultado

	wait := time.NewTimer(slotWait) // inicio de cronometro de respuesta
	defer wait.Stop() // finalizacion del cronometro al final de la funcion
	select { // switch case
	case c.slots <- struct{}{}:// hay cupo libre y el usuario puede compular
		defer func() { <-c.slots }() // liberacion una vez se acabe la compilacion
	case <-wait.C: // se acabo el timeout
		result.Error = "el servidor está ocupado compilando otros programas, intenta de nuevo en un minuto"
		result.ExitCode = 128 // dar un codigo de error arbitrario para diferenciarlo
		result.Unavailable = true // marcar que no se pudo compilar por falta de cupo
		return result
	case <-ctx.Done(): // usuario se fue por cancelacion http cerrando recursos
		result.Error = "se canceló la compilación"
		return result
	}

	// Crear una carpeta temporal aislada para guardar codigo fuente
	tmpDir, err := os.MkdirTemp("", "edutrace-*")
	if err != nil {
		result.Error = fmt.Sprintf("failed to create temp directory: %v", err)
		return result
	}
	defer os.RemoveAll(tmpDir)

	// construccion de la ruta donde se escribe el cpp
	srcPath := filepath.Join(tmpDir, "main.cpp")

	// Guardado en disco de codiigo c++, convirtiendo a bytes y con permisos de archivo lectura/escritura
	if err := os.WriteFile(srcPath, []byte(sourceCode), 0600); err != nil {
		result.Error = fmt.Sprintf("failed to write source file: %v", err)
		return result
	}
	if err := os.WriteFile(filepath.Join(tmpDir, entradaHeaderName), []byte(entradaHeader), 0600); err != nil { // una cabecera dentro de la misma carpeta para utilidades que se usen
		result.Error = fmt.Sprintf("failed to write header file of c++ %v", err)
		return result
	}

	// fase de compilacion
	compileStart := time.Now()
	compileCtx, compileCancel := context.WithTimeout(ctx, c.cfg.CompileTimeout) //  contexto hijo derivado del original con proteccion de tiempo y de cancelacion.
	defer compileCancel() // liberacion de los recursos

	name, args := c.compileCommand(tmpDir) // preparacion para el comando de servidor
	compileCmd := exec.CommandContext(compileCtx, name, args...) // preparacion del proceso externo
	compileCmd.Dir = tmpDir // preparacion de g++ 
	compileCmd.WaitDelay = time.Second // cierre de procesos por si g++ muere por timeout
	if c.cfg.Sandbox != "none" {
		compileCmd.Env = sandboxEnv() // el sandbox no hereda las claves del servidor
	}

	compileStdout := newLimitedBuffer(c.cfg.MaxOutputSize) // buffer con tamaño recortado para limitar la salida
	compileStderr := newLimitedBuffer(c.cfg.MaxOutputSize) // buffer con tamaño recortado para limitar la salida pero si es error
	compileCmd.Stdout = compileStdout // redireccion de salida estandar hacia el 
	compileCmd.Stderr = compileStderr

	compileErr := compileCmd.Run() // arranca el compilador y si hay error esto lo contiene
	result.CompileTimeMs = time.Since(compileStart).Milliseconds() // cuantos miliseguindos pasaron desde el compilador

	// procesamiento de errores de compilacion y marcado de fallos
	compilerOutput := compileStderr.String() + compileStdout.String() // union de errores
	if len(compilerOutput) > c.cfg.MaxOutputSize { // logica para el limite de recortamiento
		compilerOutput = compilerOutput[:c.cfg.MaxOutputSize] + " salida recortada por espacio"
	}
	result.CompilerOutput = compilerOutput // guardado de mensaje

	if compileErr != nil { // 
		// Compilacion fallida 
		if compileCtx.Err() == context.DeadlineExceeded { //  por tiempo limite
			result.Error = "la compilación tardó demasiado"
		}
		result.ExitCode = exitCodeFrom(compileCmd) // extrae el numero del proceso saliente return..0 o 1, -1
		for _, t := range tests {
			result.Tests = append(result.Tests, testResult(t, runOutcome{}, "el programa no compiló")) // rellenado de casos de prueba
		}
		result.Explanations = cpperrors.Explain(result) // llamado a explicar el error
		return result
	}

	// fase de ejecucion
	result.Success = true // codigo paso la fase de compilacion

	run := c.run(ctx, tmpDir, stdin, true) // ejecuta el por primera vez el programa en el sandbox 
	result.ProgramOutput, result.ExitCode, result.Error, result.RunTimeMs = run.output, run.exitCode, run.err, run.ms // asignacion de elementos en una linea
	result.Tests = c.runTests(ctx, tmpDir, tests) // ejecuta el binario con todos los casos de prueba con salida esperada / real
	result.Explanations = cpperrors.Explain(result) // explicaciones pedagogicas
	return result
}

type runOutcome struct {
	// agrupa todo lo que ocurrio en una ejecucion del programa
	output string
	exitCode int
	err string
	ms int64
	timedOut bool
}

func (c *Compiler) run(ctx context.Context, tmpDir, stdin string, display bool) runOutcome {
	var out runOutcome
	runStart := time.Now()
	runCtx, runCancel := context.WithTimeout(ctx, c.cfg.RunTimeout) // contexto hijo con 2 o 3 segundos de timeout
	defer runCancel()

	name, args := c.runCommand(tmpDir, display) // armar el comando de ejecucion
	runCmd := exec.CommandContext(runCtx, name, args...)
	runCmd.Dir = tmpDir // fija el directorio de trabajo del proceso
	runCmd.WaitDelay = time.Second // evitar bloqueos
	if display && c.cfg.Sandbox == "none" {
		runCmd.Env = append(os.Environ(), entradaEnvVar+"=1") // activar el modo educativo con variable de enterno
	} else if c.cfg.Sandbox != "none" {
		runCmd.Env = sandboxEnv() // el sandbox no hereda las claves del servidor
	}

	// flujo de lectura de entrada dada por el usuario o si esta vacio se hace con el eof
	if stdin != "" {
		runCmd.Stdin = strings.NewReader(stdin)
	}

	// Proteccion de memoria con los buffers acotados
	runStdout := newLimitedBuffer(c.cfg.MaxOutputSize)
	runStderr := newLimitedBuffer(c.cfg.MaxOutputSize)
	runCmd.Stdout = runStdout // redireccion de salida estandar hacia el buffer
	runCmd.Stderr = runStderr // redireccion de salida estandar con error

	runErr := runCmd.Run() // lanza el ejecutable
	out.ms = time.Since(runStart).Milliseconds() // calcular milisegundos

	programOutput := runStdout.String() + runStderr.String() // espacio de errores
	if len(programOutput) > c.cfg.MaxOutputSize {
		programOutput = programOutput[:c.cfg.MaxOutputSize] + " salida recortada por espacio" // recortarmiento de salida
	}
	out.output = programOutput

	if runErr != nil {
		out.exitCode = runExitCode(runCmd) // codigo de salida del codigo 
		
		if runCtx.Err() == context.DeadlineExceeded { // timeout
			out.err = "se agotó el tiempo de ejecución (revisa que no haya sido un ciclo infinito o esta esperando una entrada)"
			out.timedOut = true
		} else {
			out.err = crashMessage(out.exitCode) // traducir a un mensaje entendible loq ue bote el SOP
		}
	}
	return out
}

const (
	maxTestOutput = 2000
	maxTimeouts = 2
)

// runTests ejecuta el programa compilado con cada uno de los casos de prueba.
func (c *Compiler) runTests(ctx context.Context, tmpDir string, tests []model.TestCase) []model.TestResult {
	var results []model.TestResult // veredicto de cada prueba
	timeouts := 0 // cuantas veces se quedo colgado
	for _, t := range tests {
		if timeouts >= maxTimeouts || ctx.Err() != nil { // circuit breaker con los timeouts de una prueba
			results = append(results, testResult(t, runOutcome{}, "no se ejecutó el caso, el programa no terminó en los casos anteriores")) // evitar bloquear el slot todo el tiempo
			continue
		}
		out := c.run(ctx, tmpDir, t.Stdin, false) // pasandole la entrada de ese caso de prueba
		if out.timedOut {
			timeouts++ //contador de timeouts
		}
		results = append(results, testResult(t, out, "")) // comparar resultados con el real  y llamada a la funcion
	}
	return results
}

// construye el veredicto de un caso de prueba individual
func testResult(t model.TestCase, out runOutcome, skipped string) model.TestResult {
	//inicializar la estructura de respuesta
	r := model.TestResult{TestID: t.ID, Name: t.Name, Hidden: t.Hidden, Stdin: t.Stdin, Expected: t.Expected, Own: t.Own}
	
	switch {
	case skipped != "": // la prueba no se ejecuto por errores o timeouts
		r.Error = skipped
		return r
	case out.err != "": // fallo diagnosticado
		r.Error = out.err
	case out.exitCode != 0: // respaldo si el usuario forzo un return diferente de 0 
		r.Error = fmt.Sprintf("el programa terminó con código de salida %d", out.exitCode)
	}
	r.Output = out.output // guardado de salida
	if len(r.Output) > maxTestOutput {
		r.Output = strings.ToValidUTF8(r.Output[:maxTestOutput], "") + "salida recortada por limite de salida "
	}
	r.Passed = r.Error == "" && OutputMatches(t.Expected, out.output, t.Match) // verificacion si no hubo errores y si coincide con la salida del caso esperado
	return r
}

// estandarizacion de salida del programa en windows
func normalizeOutput(s string) string {
	var lines []string
	for _, line := range strings.Split(strings.ReplaceAll(s, "\r\n", "\n"), "\n") { // estandarizacion cabeceras de windows y separacion por arreglos
		if f := strings.Fields(line); len(f) > 0 { // parte las frases en tokens o palabras simples y descarte de lineas vacias
			lines = append(lines, strings.Join(f, " ")) 
		}
	}
	return strings.Join(lines, "\n") // union de lineas con un espacio
}

func OutputMatches(expected, output, match string) bool {
	exp, got := normalizeOutput(expected), normalizeOutput(output) //normalizacion 
	if match == model.MatchExact {
		return exp == got // coincidencia exacta
	}
	return exp != "" && strings.Contains(got, exp) // coincidencia contenida dentro de otra con exp para evitar que textos vacios esten contenidos
}

// limitedBuffer es un wrapper con capacidad maxima para proteger la RAM
type limitedBuffer struct {
	buf bytes.Buffer // donde se guardan los bytes que imprime el compiler
	max int // capacidad maxima del buffer
	truncated bool // se descarto informacion
}

// constructor que crea una instancia en heap y devuelve un puntero
func newLimitedBuffer(max int) *limitedBuffer { return &limitedBuffer{max: max} }

// Write sobreescribe el metodo Write del buffer para respetar el limite
func (b *limitedBuffer) Write(p []byte) (int, error) {
	if room := b.max + 1 - b.buf.Len(); room > 0 { // si aun hay espacio disponible incluso con un byte extra
		if len(p) > room  { // si solo cabe una parte de la informacion 
			b.buf.Write(p[:room])
			b.truncated = true
		} else {
			b.buf.Write(p) // guarda la porcion compñeta 
		}
	} else {
		b.truncated = true // si ya estaba lleno de por si
	}
	return len(p), nil // no se bloquea el proceso
}

func (b *limitedBuffer) String() string { return b.buf.String() }

// exitCodeFrom extrae el codigo de una salida determinada
func exitCodeFrom(cmd *exec.Cmd) int {
	if cmd.ProcessState != nil {
		return cmd.ProcessState.ExitCode() // mira directamente el proceso
	}
	return -1
}

// runExitCode es como exitCodeFrom, pero si el programa murió por una señal devuelve 128 + señal
func runExitCode(cmd *exec.Cmd) int {
	if cmd.ProcessState != nil {
		if ws, ok := cmd.ProcessState.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
			return 128 + int(ws.Signal())
		}
	}
	return exitCodeFrom(cmd)
}

const (
	crashAbort = "el programa se detuvo abruptamente revisa esto, suele ser una excepción no capturada"
	crashMemory  = "acceso inválido a memoria, revisa los índices de los arreglos"
	crashDivision  = "error aritmético, probablemente una división entera entre cero"
	crashStack  = "se agotó la memoria de la pila, suele ser una función que se llama a sí misma sin fin o recursivamente"
)

// crashMessage explica por qué terminó el programa si el código de salida corresponde
// a una falla ya establecida, vacío si es una salida normal (return o exit). Las señales van con su
// número de Linux, y los códigos 0xC son los de las mismas fallas en Windows.
func crashMessage(exitCode int) string {
	switch exitCode {
	case 128 + 6:
		return crashAbort
	case 128 + 7:
		return "acceso inválido a memoria"
	case 128 + 8, 0xC0000094:
		return crashDivision
	case 128 + 9:
		return "el sistema detuvo el programa posiblemente superó el límite de memoria"
	case 128 + 11, 0xC0000005:
		return crashMemory
	case 128 + 24:
		return "el programa superó el límite de tiempo de CPU"
	case 128 + 25:
		return "el programa intentó escribir un archivo más grande de lo permitido"
	case 0xC00000FD:
		return crashStack
	}
	return ""
}
