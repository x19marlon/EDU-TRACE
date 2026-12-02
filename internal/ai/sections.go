package ai

import (
	"fmt"
	"strings"

	"github.com/marlon/edu-trace/internal/model"
)

// titulos de las tres preguntas de Hattie y Timperley que debe tener toda retroalimentacion
var sectionTitles = [3]string{"¿Hacia dónde voy?", "¿Cómo voy?", "¿Qué sigue?"}

// quita las tildes para comparar titulos aunque el modelo las omita
var accentFolder = strings.NewReplacer("á", "a", "é", "e", "í", "i", "ó", "o", "ú", "u", "ü", "u", "ñ", "n")

// reduce una linea a solo letras minusculas sin tildes para reconocer un titulo sin importar el formato
func headingKey(line string) string {
	line = accentFolder.Replace(strings.ToLower(strings.TrimSpace(line))) // minusculas y sin tildes
	line = strings.TrimLeft(line, "#*-_> 0123456789.)") // quita marcas de markdown y numeracion del inicio
	var b strings.Builder
	for _, r := range line {
		if r >= 'a' && r <= 'z' { // solo deja letras
			b.WriteRune(r)
		}
	}
	return b.String()
}

// claves de los tres titulos calculadas una sola vez
var sectionKeys = func() [3]string {
	var keys [3]string
	for i, t := range sectionTitles {
		keys[i] = headingKey(t)
	}
	return keys
}()

// busca en que linea esta cada titulo, -1 si no aparece
func findSections(lines []string) [3]int {
	pos := [3]int{-1, -1, -1} // ninguno encontrado al inicio
	for i, line := range lines {
		if len(line) > 60 { // una linea larga no es un titulo
			continue
		}
		key := headingKey(line)
		for j, k := range sectionKeys {
			if key == k && pos[j] < 0 { // se queda con la primera aparicion
				pos[j] = i
			}
		}
	}
	return pos
}

// devuelve los titulos que faltan en el texto
func MissingSections(text string) []string {
	var missing []string
	for i, p := range findSections(strings.Split(text, "\n")) {
		if p < 0 { // no se encontro ese titulo
			missing = append(missing, sectionTitles[i])
		}
	}
	return missing
}

// completa las secciones que falten con un texto de respaldo, devuelve true si ya estaban todas
func EnsureSections(text string, fallback [3]string) (string, bool) {
	text = strings.TrimRight(text, "\n ") // quita saltos y espacios del final
	lines := strings.Split(text, "\n")
	pos := findSections(lines)
	if pos[0] >= 0 && pos[1] >= 0 && pos[2] >= 0 { // estan las tres, no se cambia nada
		return text, true
	}
	block := func(i int) []string { return []string{"## " + sectionTitles[i], fallback[i], ""} } // titulo con su texto de respaldo
	if pos[0] < 0 && pos[1] < 0 && pos[2] < 0 { // no hay ninguna, todo el texto pasa a ser "¿Cómo voy?"
		out := append(block(0), "## "+sectionTitles[1])
		out = append(out, lines...)
		out = append(out, "")
		out = append(out, block(2)...)
		return strings.TrimRight(strings.Join(out, "\n"), "\n"), false
	}
	// faltan algunas, se insertan antes de la siguiente que si existe
	insertAt := map[int][]string{} // lineas a insertar antes de cada posicion
	var tail []string // lineas que van al final
	for i := range pos {
		if pos[i] >= 0 { // esta seccion ya existe
			continue
		}
		next := -1 // posicion de la siguiente seccion que existe
		for j := i + 1; j < len(pos); j++ {
			if pos[j] >= 0 {
				next = pos[j]
				break
			}
		}
		if next < 0 { // no hay una seccion despues, va al final
			tail = append(tail, append([]string{""}, block(i)...)...)
		} else {
			insertAt[next] = append(insertAt[next], block(i)...)
		}
	}
	var out []string
	for i, line := range lines { // copia el texto insertando los bloques que faltan
		out = append(out, insertAt[i]...)
		out = append(out, line)
	}
	out = append(out, tail...)
	return strings.TrimRight(strings.Join(out, "\n"), "\n"), false
}

// resumen de como le fue al codigo, se usa para escoger el texto de respaldo
type Outcome struct {
	Statement bool // hay enunciado
	Compiled bool // se compilo esta version
	Success bool // compilo sin errores
	RunFailed bool // fallo al ejecutar
	TestsPassed int // casos que pasaron
	TestsTotal int // casos en total
}

// arma el resumen a partir de la peticion de retroalimentacion
func OutcomeOf(fb model.FeedbackRequest, statement string) Outcome {
	o := Outcome{Statement: strings.TrimSpace(statement) != "", Compiled: fb.Compiled, Success: fb.Success,
		RunFailed: fb.RunError != "" || fb.ExitCode != 0} // fallo si hubo error o el codigo de salida no es 0
	o.TestsPassed, o.TestsTotal = countPassed(fb.Tests)
	return o
}

// cuenta cuantos casos pasaron y cuantos hay
func countPassed(results []model.TestResult) (int, int) {
	passed := 0
	for _, r := range results {
		if r.Passed {
			passed++
		}
	}
	return passed, len(results)
}

// textos de respaldo para cada seccion segun como le fue al codigo
func FallbackSections(o Outcome) [3]string {
	var f [3]string
	// ¿hacia donde voy?
	if o.Statement {
		f[0] = "Tu meta es que el programa haga lo que pide el enunciado del taller. Este trabajo desarrolla el RAE 4: implementar en C++."
	} else {
		f[0] = "Tu meta es que el programa resuelva correctamente el problema que te propusiste. Este trabajo desarrolla el RAE 4: implementar en C++."
	}
	testsFailing := o.TestsTotal > 0 && o.TestsPassed < o.TestsTotal // hay casos que no pasan
	// ¿como voy? y ¿que sigue?
	switch {
	case !o.Compiled: // no ha compilado esta version
		f[1] = "Todavía no compilaste esta versión, así que aún no sabemos si tiene errores."
		f[2] = "Compila tu código y lee con calma el primer mensaje que aparezca antes de cambiar otra cosa."
	case !o.Success: // error de compilacion
		f[1] = "Tu código todavía no compila: el compilador encontró al menos un error."
		f[2] = "Lee el primer error del compilador, ubica la línea que indica y pregúntate qué falta o sobra en ella; luego vuelve a compilar."
	case o.RunFailed: // error al ejecutar
		f[1] = "Tu programa compila, pero la ejecución terminó con un problema."
		f[2] = "Ejecuta tu programa con una entrada pequeña y muestra con cout el valor de tus variables en cada paso para ver dónde deja de pasar lo que esperas."
	case testsFailing: // casos que no pasan
		f[1] = fmt.Sprintf("Tu programa compila y pasa %d de %d casos de prueba del profesor.", o.TestsPassed, o.TestsTotal)
		f[2] = "Ejecuta tu programa con la entrada del caso que no pasa y compara su salida, línea por línea, con la salida esperada: ¿en qué punto empiezan a diferir?"
	default: // todo funciona
		f[1] = "Tu programa compila y se ejecuta."
		if o.TestsTotal > 0 {
			f[1] = fmt.Sprintf("Tu programa compila y pasa los %d casos de prueba del profesor.", o.TestsTotal)
		}
		f[2] = "Prueba tu programa con casos borde (por ejemplo, cero, un número negativo o el valor más grande permitido) y comprueba que la salida siga siendo correcta."
	}
	return f
}

// guarda todo lo que el modelo va enviando mientras se lo pasa al estudiante
type SectionTracker struct {
	out func(string) // funcion que envia cada parte al navegador
	b strings.Builder // texto acumulado
}

// crea el acumulador
func NewSectionTracker(out func(string)) *SectionTracker { return &SectionTracker{out: out} }

// guarda la parte y la reenvia
func (t *SectionTracker) Write(s string) {
	t.b.WriteString(s)
	t.out(s)
}

// texto completo recibido hasta ahora
func (t *SectionTracker) Text() string { return t.b.String() }

const maxTestDetails = 2 // casos fallidos que se describen con detalle

// escribe para el modelo el resumen de los casos de prueba y el detalle de los que fallan
func writeTests(b *strings.Builder, results []model.TestResult) {
	if len(results) == 0 { // sin casos de prueba no se escribe nada
		return
	}
	passed, total := countPassed(results)
	fmt.Fprintf(b, "Casos de prueba del profesor: pasa %d de %d.\n", passed, total)
	shown := 0 // casos ya descritos con detalle
	for i, r := range results {
		if r.Passed { // solo interesan los que fallan
			continue
		}
		name := r.Name
		if name == "" { // nombre por defecto
			name = fmt.Sprintf("Caso %d", i+1)
		}
		if r.Hidden { // de los ocultos no se da ningun dato al modelo
			fmt.Fprintf(b, "- %s (oculto para el estudiante): no pasa. No reveles nada de este caso.\n", name)
			continue
		}
		if shown >= maxTestDetails { // despues del limite solo se dice que no pasa
			fmt.Fprintf(b, "- %s: no pasa.\n", name)
			continue
		}
		shown++
		fmt.Fprintf(b, "- %s: no pasa. Entrada: %q. Salida esperada: %q. Salida obtenida: %q.", name,
			truncate(r.Stdin, 200), truncate(r.Expected, 200), truncate(r.Output, 200)) // detalle del caso
		if r.Error != "" {
			fmt.Fprintf(b, " Problema: %s.", r.Error)
		}
		b.WriteString("\n")
	}
	b.WriteString("\n")
}
