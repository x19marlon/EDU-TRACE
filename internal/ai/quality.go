package ai

import (
	"fmt"
	"regexp"
	"strings"
)

// resultado de la revision automatica de calidad del codigo
type QualityReport struct {
	Readability string // observacion de legibilidad
	Maintainability string // observacion de mantenibilidad
	Documentation string // observacion de documentacion
	issues [3]bool // cuales de las tres observaciones son un problema
}

// devuelve solo las observaciones que son problemas
func (q QualityReport) Problems() []string {
	var out []string
	for i, line := range []string{q.Readability, q.Maintainability, q.Documentation} {
		if q.issues[i] { // esta observacion señala un problema
			out = append(out, line)
		}
	}
	return out
}

// expresiones regulares para analizar el codigo C++
var (
	declPattern = regexp.MustCompile(`^\s*(?:const\s+)?(?:unsigned\s+|long\s+)*(?:int|double|float|char|bool|string|long)\s+([^;()]+);`) // declaracion de variables
	identPattern = regexp.MustCompile(`^[A-Za-z_]\w*`) // nombre de una variable
	stringLiteral = regexp.MustCompile(`"(?:\\.|[^"\\])*"|'(?:\\.|[^'\\])*'`) // texto entre comillas
)

// limites de la revision de calidad
const (
	longLine = 100 // caracteres de una linea muy larga
	longMain = 50 // lineas de un main muy largo
	maxRefs = 3 // lineas que se citan como maximo
)

// convierte una lista de numeros de linea en texto, por ejemplo "las líneas 3, 5 y 8"
func lineRefs(lines []int) string {
	if len(lines) > maxRefs { // solo cita las primeras
		lines = lines[:maxRefs]
	}
	parts := make([]string, len(lines))
	for i, n := range lines {
		parts[i] = fmt.Sprint(n)
	}
	if len(parts) == 1 { // singular
		return "la línea " + parts[0]
	}
	return "las líneas " + strings.Join(parts[:len(parts)-1], ", ") + " y " + parts[len(parts)-1] // plural con "y" antes de la ultima
}

// revisa el codigo linea por linea y arma las observaciones de legibilidad, mantenibilidad y documentacion
func AnalyzeQuality(code string) QualityReport {
	lines := strings.Split(strings.ReplaceAll(strings.TrimRight(code, "\n"), "\r\n", "\n"), "\n") // lineas del codigo con saltos normalizados
	var unindented, long, shortNames, globals []int // lineas con cada problema
	var shortList []string // nombres de una sola letra encontrados
	comments, depth, mainDepth, mainLines := 0, 0, -1, 0 // comentarios, nivel de llaves, nivel donde empieza main y lineas de main
	tabs, spaces, mainDone := false, false, false // tipos de sangria usados y si main ya termino
	seen := map[string][]int{} // lineas donde aparece cada instruccion
	for i, raw := range lines {
		n := i + 1 // numero de linea empezando en 1
		if strings.Contains(raw, "//") || strings.Contains(raw, "/*") { // la linea tiene comentario
			comments++
		}
		stmt := stringLiteral.ReplaceAllString(strings.TrimSpace(raw), `""`) // vacia los textos para no confundir su contenido con codigo
		if idx := strings.Index(stmt, "//"); idx >= 0 { // quita el comentario de la linea
			stmt = strings.TrimSpace(stmt[:idx])
		}
		indent := raw[:len(raw)-len(strings.TrimLeft(raw, " \t"))] // espacios del inicio
		tabs = tabs || strings.Contains(indent, "\t")
		spaces = spaces || strings.Contains(indent, " ")
		if stmt != "" && depth > 0 && indent == "" && !strings.HasPrefix(stmt, "}") && !strings.HasPrefix(stmt, "#") { // instruccion dentro de llaves sin sangria
			unindented = append(unindented, n)
		}
		if len([]rune(raw)) > longLine { // linea demasiado larga
			long = append(long, n)
		}
		if m := declPattern.FindStringSubmatch(stmt); m != nil { // es una declaracion de variables
			if depth == 0 && !strings.HasPrefix(stmt, "const") { // fuera de funciones y no constante es global
				globals = append(globals, n)
			}
			for _, part := range strings.Split(m[1], ",") { // revisa cada variable declarada
				name := identPattern.FindString(strings.TrimSpace(part))
				if len(name) == 1 && !strings.Contains("ijkn", name) { // una letra que no es contador comun
					shortNames = append(shortNames, n)
					shortList = append(shortList, name)
				}
			}
		}
		if len(stmt) >= 12 && stmt != "return 0;" && !strings.HasPrefix(stmt, "#") && !strings.HasPrefix(stmt, "using") { // instrucciones largas que vale la pena detectar si se repiten
			seen[stmt] = append(seen[stmt], n)
		}
		if mainDepth < 0 && strings.Contains(stmt, "main(") { // inicio de main
			mainDepth = depth
		}
		depth = max(0, depth+strings.Count(stmt, "{")-strings.Count(stmt, "}")) // actualiza el nivel de llaves
		switch { // cuenta las lineas dentro de main
		case mainDepth < 0 || mainDone: // fuera de main
		case depth > mainDepth: // dentro de main
			mainLines++
		case mainLines > 0: // se cerro la llave de main
			mainDone = true
		}
	}

	// observacion de legibilidad, se escoge el problema mas importante
	var r QualityReport
	switch {
	case len(unindented) > 0:
		r.Readability = fmt.Sprintf("Legibilidad: revisa la sangría de %s; lo que va dentro de unas llaves se escribe más adentro para ver dónde empieza y termina cada bloque.", lineRefs(unindented))
	case tabs && spaces:
		r.Readability = "Legibilidad: mezclas tabulaciones y espacios en la sangría; usa uno solo para que el código se vea igual en cualquier editor."
	case len(shortNames) > 0:
		r.Readability = fmt.Sprintf("Legibilidad: nombres como «%s» (%s) no dicen qué guardan; un nombre descriptivo ayuda a entender el programa sin leerlo todo.", strings.Join(unique(shortList), "», «"), lineRefs(shortNames))
	case len(long) > 0:
		r.Readability = fmt.Sprintf("Legibilidad: %s es muy larga; dividirla hace más fácil leerla.", lineRefs(long))
	default: // sin problemas
		r.Readability = "Legibilidad: la sangría es consistente y los nombres se entienden."
	}
	r.issues[0] = len(unindented) > 0 || (tabs && spaces) || len(shortNames) > 0 || len(long) > 0

	// observacion de mantenibilidad
	var repeated []int // lineas de la instruccion mas repetida
	repeatedText := ""
	for text, at := range seen {
		if len(at) >= 3 && len(at) > len(repeated) { // aparece 3 o mas veces y mas que la anterior
			repeated, repeatedText = at, text
		}
	}
	switch {
	case len(repeated) > 0:
		r.Maintainability = fmt.Sprintf("Mantenibilidad: «%s» se repite %d veces (%s); si tuvieras que cambiarla, tendrías que hacerlo en cada lugar. Busca una forma de escribirla una sola vez.", truncate(repeatedText, 60), len(repeated), lineRefs(repeated))
	case len(globals) > 0:
		r.Maintainability = fmt.Sprintf("Mantenibilidad: %s declara una variable global; declárala dentro de la función que la usa para que sea más fácil seguir quién la cambia.", lineRefs(globals))
	case mainLines > longMain:
		r.Maintainability = fmt.Sprintf("Mantenibilidad: main tiene %d líneas; separarlo en partes con una tarea cada una facilita modificarlo.", mainLines)
	default: // sin problemas
		r.Maintainability = "Mantenibilidad: no hay instrucciones repetidas ni variables globales, así que el programa es fácil de modificar."
	}
	r.issues[1] = len(repeated) > 0 || len(globals) > 0 || mainLines > longMain

	// observacion de documentacion
	switch {
	case comments == 0 && len(lines) > 8: // programa mediano sin comentarios
		r.Documentation = "Documentación: no hay comentarios; agrega uno breve que diga qué resuelve el programa y otro antes de cada parte importante."
	case comments == 0: // programa corto sin comentarios
		r.Documentation = "Documentación: con un comentario al inicio que diga qué resuelve el programa es suficiente."
	default:
		r.Documentation = fmt.Sprintf("Documentación: tienes %d %s; procura que expliquen el porqué de cada parte y no repitan lo que ya dice el código.", comments, plural(comments, "comentario", "comentarios"))
	}
	r.issues[2] = comments == 0 && len(lines) > 8 // solo es problema si el programa no es corto
	return r
}

// quita los elementos repetidos conservando el orden
func unique(items []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, s := range items {
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}

// escoge la palabra en singular o plural segun n
func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

// palabras que indican que la respuesta ya habla de cada aspecto de calidad
var qualityKeys = [3][]string{
	{"legib", "sangr", "indent"}, // legibilidad
	{"mantenib", "repet", "repit", "global"}, // mantenibilidad
	{"document", "comentario"}, // documentacion
}

// revisa cuales de los tres aspectos no menciona el texto
func missingQuality(text string) [3]bool {
	folded := accentFolder.Replace(strings.ToLower(text)) // minusculas y sin tildes
	var missing [3]bool
	for i, keys := range qualityKeys {
		missing[i] = true // falta hasta que se encuentre una palabra
		for _, k := range keys {
			if strings.Contains(folded, k) {
				missing[i] = false
			}
		}
	}
	return missing
}

// nombres de los aspectos de calidad
var qualityNames = [3]string{"legibilidad", "mantenibilidad", "documentación"}

// devuelve los nombres de los aspectos de calidad que faltan en el texto
func MissingQuality(text string) []string {
	var out []string
	for i, missing := range missingQuality(text) {
		if missing {
			out = append(out, qualityNames[i])
		}
	}
	return out
}

// agrega las observaciones de calidad que falten antes de la seccion "¿Qué sigue?"
func EnsureQuality(text string, q QualityReport) (string, bool) {
	missing := missingQuality(text)
	if !missing[0] && !missing[1] && !missing[2] { // ya estan las tres
		return text, true
	}
	var block []string // bloque que se va a insertar
	if !strings.Contains(accentFolder.Replace(strings.ToLower(text)), "calidad del codigo") { // agrega el titulo si no esta
		block = append(block, "**Calidad del código**")
	}
	for i, line := range []string{q.Readability, q.Maintainability, q.Documentation} {
		if missing[i] { // solo agrega las que faltan
			block = append(block, "- "+line)
		}
	}
	block = append(block, "")
	lines := strings.Split(strings.TrimRight(text, "\n "), "\n")
	pos := findSections(lines)[2] // linea de "¿Qué sigue?"
	if pos < 0 { // si no existe se agrega al final
		return strings.Join(append(append(lines, ""), block...), "\n"), false
	}
	out := append([]string{}, lines[:pos]...) // lineas antes de "¿Qué sigue?"
	out = append(out, block...)
	out = append(out, lines[pos:]...) // resto del texto
	return strings.Join(out, "\n"), false
}

// indica si la respuesta ya traia las secciones y la calidad
type Checks struct {
	SectionsOK bool // estaban las tres secciones
	QualityOK bool // estaban los tres aspectos de calidad
}

// completa secciones y calidad de una retroalimentacion antes de mostrarla
func Finalize(text string, o Outcome, q QualityReport) (string, Checks) {
	fixed, sections := EnsureSections(text, FallbackSections(o)) // completa las secciones
	fixed, quality := EnsureQuality(fixed, q) // completa la calidad
	return fixed, Checks{SectionsOK: sections, QualityOK: quality}
}

// escribe para el modelo los problemas de estilo ya detectados
func writeStyle(b *strings.Builder, problems []string) {
	if len(problems) == 0 { // sin problemas no se escribe nada
		return
	}
	b.WriteString("Revisión automática de estilo (datos ya verificados; úsalos en «Calidad del código»):\n")
	for _, p := range problems {
		b.WriteString("- " + p + "\n")
	}
	b.WriteString("\n")
}
