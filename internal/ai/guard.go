package ai

import (
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)


// limites y textos del filtro anti-solucion
const (
	maxExampleLines = 3 // lineas nuevas de codigo que se permiten como ejemplo
	omittedBlock = "Código omitido por EduTrace Aquí la IA escribió código que podría resolver tu ejercicio. Inténtalo tú con las pistas, si te atascas, pregúntale a tu docente.\n" // texto que reemplaza un bloque de codigo con la solucion
	omittedInline = "**omitido**" // texto que reemplaza un fragmento de codigo dentro de una frase
)

// expresiones regulares del filtro
var (
	identRe = regexp.MustCompile(`[a-z_][a-z0-9_]*`) // nombres de variables o funciones
	quotedRe = regexp.MustCompile(`"(\\.|[^"\\])*"|'(\\.|[^'\\])*'`) // textos entre comillas
	lineNumRe = regexp.MustCompile(`^\d+\s*\|`) // numero de linea al inicio, como "7 |"
	accents = strings.NewReplacer("á", "a", "é", "e", "í", "i", "ó", "o", "ú", "u", "ü", "u", "ñ", "n") // quita tildes
)


// palabras de C++ que no cuentan como nombres del estudiante
var cppWords = wordSet(`int float double char bool void long short unsigned signed const auto string
	if else for while do switch case default break continue return true false
	include define iostream iomanip cmath cstdlib ctime using namespace std cout cin endl main
	getline setprecision fixed sqrt pow abs max min size length sizeof new delete struct  private nullptr null printf scanf rand srand time`)

// convierte una lista de palabras separadas por espacios en un conjunto
func wordSet(s string) map[string]bool {
	set := map[string]bool{}
	for _, w := range strings.Fields(s) { // recorre cada palabra
		set[w] = true
	}
	return set
}


// quita el comentario // de una linea
func withoutComment(line string) string {
	if i := strings.Index(line, "//"); i >= 0 { // busca donde empieza el comentario
		return line[:i]
	}
	return line
}


// quita espacios y comentarios de cada linea para comparar codigo sin importar el formato
func flatten(s string) string {
	lines := strings.Split(s, "\n") // separa en lineas
	for i, line := range lines {
		lines[i] = strings.Map(func(r rune) rune { // recorre cada caracter de la linea
			if unicode.IsSpace(r) { // los espacios se eliminan
				return -1
			}
			return r
		}, withoutComment(line))
	}
	return strings.Join(lines, "\n")
}


// lista los nombres propios que aparecen en el texto, sin repetir y sin palabras de C++
func names(s string, minLen int) []string {
	var out []string
	seen := map[string]bool{} // nombres ya agregados
	for _, line := range strings.Split(s, "\n") {
		line = quotedRe.ReplaceAllString(withoutComment(line), "") // quita comentarios y textos entre comillas
		for _, n := range identRe.FindAllString(accents.Replace(strings.ToLower(line)), -1) { // busca nombres en minusculas y sin tildes
			if len(n) >= minLen && !cppWords[n] && !seen[n] { // nombre suficientemente largo, que no es de C++ y no repetido
				seen[n] = true
				out = append(out, n)
			}
		}
	}
	return out
}


// lo que el estudiante ya escribio, para saber si la IA solo lo esta citando
type studentRef struct {
	flat string // codigo y textos sin espacios
	names map[string]bool // nombres que uso el estudiante
}

// arma la referencia con el codigo y los textos del estudiante
func newStudentRef(code string, texts []string) *studentRef {
	r := &studentRef{flat: flatten(code), names: map[string]bool{}} // empieza con el codigo aplanado
	for _, n := range names(code, 1) { // todos los nombres del codigo
		r.names[n] = true
	}
	for _, t := range texts { // enunciado y mensajes del estudiante
		r.flat += "\n" + flatten(t) // se agregan al texto de referencia
		for _, n := range names(t, 3) { // de los textos solo nombres de 3 letras o mas
			r.names[n] = true
		}
	}
	return r
}


// indica si el fragmento ya esta en lo que escribio el estudiante
func (r *studentRef) quotes(s string) bool {
	f := flatten(s) // fragmento aplanado
	return f == "" || strings.Contains(r.flat, f) // vacio o copiado del estudiante
}


// indica si el fragmento es el codigo del estudiante modificado, es decir una posible correccion
func (r *studentRef) rewrites(s string) bool {
	if r.quotes(s) { // si es una cita exacta no es una correccion
		return false
	}
	short, fresh := 0, false // nombres cortos del estudiante y si hay nombres nuevos
	for _, n := range names(s, 1) { // revisa cada nombre del fragmento
		switch {
		case !r.names[n]: // nombre que el estudiante no uso
			fresh = true
		case len(n) > 1: // usa un nombre largo del estudiante, toca su codigo
			return true
		default: // nombre de una letra del estudiante
			short++
		}
	}
	return short > 1 || !fresh && r.nearCopy(flatten(s)) // varios nombres cortos o casi igual a una linea del estudiante
}


// indica si el fragmento se parece mucho a alguna parte del codigo del estudiante usando distancia de edicion
func (r *studentRef) nearCopy(f string) bool {
	if len(f) < 4 || len(f) > 200 { // muy corto o muy largo no se compara
		return false
	}
	limit := max(1, len(f)/4) // se permite cambiar hasta un cuarto de los caracteres
	prev, cur := make([]int, len(f)+1), make([]int, len(f)+1) // filas de la tabla de distancias
	for _, line := range strings.Split(r.flat, "\n") { // compara contra cada linea del estudiante
		
		for j := range prev { // reinicia la primera fila
			prev[j] = j
		}
		for i := 0; i < len(line); i++ { // avanza por los caracteres de la linea
			cur[0] = 0 // el fragmento puede empezar en cualquier posicion
			for j := 1; j <= len(f); j++ {
				cost := 1 // cuesta 1 si los caracteres son distintos
				if line[i] == f[j-1] {
					cost = 0
				}
				cur[j] = min(prev[j-1]+cost, prev[j]+1, cur[j-1]+1) // cambio, borrado o insercion
			}
			if cur[len(f)] <= limit { // encontro una parte parecida
				return true
			}
			prev, cur = cur, prev // intercambia las filas
		}
	}
	return false
}


// indica si un bloque de codigo de la IA filtra la solucion
func (r *studentRef) blockLeaks(lines []string) bool {
	fresh, program := 0, false // lineas nuevas y si el bloque es un programa completo
	for _, line := range lines {
		t := strings.TrimSpace(lineNumRe.ReplaceAllString(strings.TrimSpace(line), "")) // quita espacios y numero de linea
		if strings.HasPrefix(t, "```") || strings.Trim(t, "{}();") == "" { // marcas de bloque y lineas de solo llaves no cuentan
			continue // se salta
		}
		if strings.Contains(flatten(t), "main(") { // el bloque tiene un main, es un programa completo
			program = true
		}
		if r.quotes(t) {
			continue // cita del estudiante, se permite
		}
		if r.rewrites(t) { // corrige el codigo del estudiante
			return true
		}
		fresh++ // linea nueva
	}
	return fresh > maxExampleLines || program && fresh > 0 // demasiadas lineas nuevas o un programa con lineas nuevas
}

// decide si una linea empieza codigo, ready es false cuando aun no se puede saber
func codeStart(t string, final bool) (code, ready bool) {
	if t == "" { // linea vacia
		return false, final
	}
	c := t[0] // primer caracter
	switch {
	case c == '#': // directiva o titulo markdown
		if len(t) == 1 {
			return false, final
		}
		return t[1] != '#' && t[1] != ' ', true // #include es codigo, ## o # seguido de espacio es un titulo
	case strings.IndexByte("{}/;", c) >= 0: // llaves, comentarios o punto y coma son codigo
		return true, true
	case '0' <= c && c <= '9': // empieza con numero
		rest := strings.TrimLeft(t, "0123456789 ") // lo que sigue al numero
		if rest == "" {
			return false, final
		}
		return rest[0] == '|', true // es codigo si viene numerado como "7 |"
	case c != '_' && !unicode.IsLetter(firstRune(t)): // simbolos como viñetas no son codigo
		return false, true // simbolo, no es codigo
	}
	end := strings.IndexFunc(t, func(r rune) bool { return r != '_' && !unicode.IsLetter(r) && !unicode.IsDigit(r) }) // fin de la primera palabra
	if end < 0 { // toda la linea es una palabra
		return cppWords[strings.ToLower(t)], final
	}
	word, rest := strings.ToLower(t[:end]), t[end:] // primera palabra y el resto
	if cppWords[word] || strings.HasPrefix(rest, "::") || strings.IndexByte("[(", rest[0]) >= 0 { // palabra de C++, std:: o llamada o indice
		return true, true // es codigo
	}
	rest = strings.TrimLeft(rest, " \t") // quita espacios despues de la palabra
	if rest == "" {
		return false, final
	}
	for _, op := range []string{"=", "+=", "-=", "*=", "/=", "%=", "++", "--", "<<", ">>"} { // operadores de asignacion o flujo
		if strings.HasPrefix(rest, op) { // nombre seguido de operador, es codigo
			return true, true // asignacion u operacion
		}
	}
	return false, true // es texto normal
}

// primer caracter completo del texto
func firstRune(s string) rune {
	r, _ := utf8.DecodeRuneInString(s)
	return r
}


// filtro que recibe la respuesta de la IA por partes y oculta el codigo que daria la solucion
type SolutionGuard struct {
	ref *studentRef // lo que escribio el estudiante
	emit func(string) // funcion que envia el texto ya revisado
	buf string // texto recibido que aun no se procesa
	prose bool // se esta dentro de una linea de texto normal
	fence bool // se esta dentro de un bloque ```
	span bool // se esta dentro de un fragmento entre comillas invertidas
	spanText string // texto del fragmento actual
	held []string // lineas de codigo retenidas hasta decidir si se muestran
	omitted int // cuantas veces se oculto codigo
}


// crea el filtro con el codigo y los textos del estudiante
func NewSolutionGuard(emit func(string), code string, texts ...string) *SolutionGuard {
	return &SolutionGuard{ref: newStudentRef(code, texts), emit: emit}
}


// cuantas partes se ocultaron
func (g *SolutionGuard) Omitted() int { return g.omitted }


// recibe una parte de la respuesta
func (g *SolutionGuard) Write(token string) {
	g.buf += token // la agrega al pendiente
	g.process(false) // procesa lo que ya se puede decidir
}


// termina la respuesta y envia lo pendiente
func (g *SolutionGuard) Close() {
	g.process(true) // procesa todo lo que queda
	if g.span { // fragmento sin cerrar, se envia tal cual
		g.out("`" + g.spanText)
		g.span = false
	}
	g.fence = false // cierra el bloque abierto
	g.release() // decide sobre las lineas retenidas
}

// envia el texto si no esta vacio
func (g *SolutionGuard) out(s string) {
	if s != "" {
		g.emit(s)
	}
}

// procesa el pendiente segun en que parte del texto se este
func (g *SolutionGuard) process(final bool) {
	for g.buf != "" { // mientras haya texto pendiente
		switch {
		case g.prose: // linea de texto normal
			g.proseText()
		case g.fence: // dentro de un bloque de codigo
			if !g.fenceLine(final) { // falta el resto de la linea
				return
			}
		default: // inicio de una linea nueva
			if !g.lineStart(final) { // aun no se sabe que tipo de linea es
				return
			}
		}
	}
}


// devuelve la siguiente linea del pendiente y si ya esta completa
func (g *SolutionGuard) nextLine(final bool) (string, bool) {
	if nl := strings.IndexByte(g.buf, '\n'); nl >= 0 { // hay un salto de linea
		return g.buf[:nl+1], true
	}
	return g.buf, final
}


// decide que hacer con el inicio de una linea
func (g *SolutionGuard) lineStart(final bool) bool {
	line, complete := g.nextLine(final) // linea actual
	t := strings.TrimSpace(line) // sin espacios
	if strings.HasPrefix(t, "```") || strings.HasPrefix("```", t) { // puede ser una marca de bloque
		if !complete { // esperar a tener la linea completa
			return false 
		}
		if t == "" { // linea vacia
			if len(g.held) > 0 { // si hay codigo retenido se retiene tambien
				g.held = append(g.held, line)
			} else {
				g.out(line)
			}
			g.buf = g.buf[len(line):]
			return true
		}
		if strings.HasPrefix(t, "```") { // abre un bloque de codigo
			g.release() // decide sobre lo retenido antes
			g.fence = true // entra al bloque
			g.held = []string{line} // retiene la marca de apertura
			g.buf = g.buf[len(line):]
			return true
		}
	}
	code, ready := codeStart(t, complete) // revisa si la linea es codigo
	if !ready || code && !complete { // aun no se puede decidir
		return false
	}
	if code { // linea de codigo fuera de bloque, se retiene
		g.held = append(g.held, line)
		g.buf = g.buf[len(line):]
		return true
	}
	g.release()
	g.prose = true // es texto normal
	return true
}

// retiene una linea dentro de un bloque de codigo
func (g *SolutionGuard) fenceLine(final bool) bool {
	line, complete := g.nextLine(final) // linea actual
	if !complete { // esperar la linea completa
		return false
	}
	g.held = append(g.held, line) // se retiene
	g.buf = g.buf[len(line):]
	if strings.HasPrefix(strings.TrimSpace(line), "```") { // cierre del bloque
		g.fence = false // sale del bloque
		g.release()
	}
	return true
}

// envia texto normal revisando los fragmentos entre comillas invertidas
func (g *SolutionGuard) proseText() {
	for g.buf != "" {
		i := strings.IndexAny(g.buf, "`\n") // busca una comilla invertida o un salto de linea
		if i < 0 { // no hay ninguno, todo es texto
			if g.span { // dentro de un fragmento se acumula
				g.spanText += g.buf
			} else {
				g.out(g.buf) // fuera de un fragmento se envia
			}
			g.buf = ""
			return
		}
		c := g.buf[i] // caracter encontrado
		switch {
		case g.span && c == '`': // cierre del fragmento
			g.closeSpan(g.spanText + g.buf[:i])
		case g.span: // salto de línea sin cerrar el fragmento: se envía tal cual
			g.out("`" + g.spanText + g.buf[:i])
			g.span = false
		default: // texto antes del caracter encontrado
			g.out(g.buf[:i])
			if c == '`' { // abre un fragmento
				g.span, g.spanText = true, ""
			}
		}
		g.buf = g.buf[i+1:] // avanza en el pendiente
		if c == '\n' { // fin de la linea de texto
			g.out("\n")
			g.prose = false
			return
		}
	}
}

// revisa un fragmento entre comillas invertidas y lo envia u oculta
func (g *SolutionGuard) closeSpan(text string) {
	if g.ref.rewrites(text) { // el fragmento corrige el codigo del estudiante
		g.omitted++ // cuenta lo ocultado
		g.out(omittedInline) // se reemplaza por omitido
	} else {
		g.out("`" + text + "`") // se envia tal cual
	}
	g.span = false
}


// decide si las lineas de codigo retenidas se muestran o se ocultan
func (g *SolutionGuard) release() {
	if len(g.held) == 0 { // nada retenido
		return
	}
	if g.ref.blockLeaks(g.held) { // el bloque daria la solucion
		g.omitted++ // cuenta lo ocultado
		end := len(g.held) // busca las lineas vacias del final para conservarlas
		for end > 0 && strings.TrimSpace(g.held[end-1]) == "" {
			end-- // linea vacia final
		}
		g.out(omittedBlock + strings.Join(g.held[end:], "")) // reemplaza el bloque por el aviso
	} else {
		g.out(strings.Join(g.held, "")) // bloque permitido, se envia completo
	}
	g.held = nil // vacia lo retenido
}


// aplica el filtro a un texto completo de una vez
func FilterSolution(text, code string, texts ...string) (string, int) {
	var b strings.Builder
	g := NewSolutionGuard(func(s string) { b.WriteString(s) }, code, texts...) // filtro que escribe en b
	g.Write(text) // procesa todo el texto
	g.Close() // termina
	return b.String(), g.Omitted()
}
