package similarity

import (
	"hash/fnv"
	"sort"
	"strings"
	"unicode"
)

// parametros del algoritmo de huellas (winnowing)
const (
	kgram = 6 // cuantos tokens seguidos forman una huella
	window = 4 // tamaño de la ventana donde se elige la huella minima
	minPrints = 8 // huellas minimas para comparar un codigo
)

// palabras que se conservan tal cual al tokenizar
var keep = map[string]bool{}

// llena el conjunto de palabras clave de C++ y de la biblioteca estandar
func init() {
	for _, w := range strings.Fields(`if else for while do switch case default break continue return int long short double float char bool void
		unsigned signed const auto struct class true false new delete sizeof using namespace std cout cin endl string vector getline
		main include iostream cmath sqrt pow abs max min swap sort size push_back length`) {
		keep[w] = true
	}
}

// convierte el codigo en una lista de tokens, cambiando nombres por V, numeros por N y textos por S o C
func Tokenize(code string) []string {
	var out []string // tokens resultantes
	r := []rune(code) // caracteres del codigo
	for i := 0; i < len(r); {
		c := r[i] // caracter actual
		switch {
		case unicode.IsSpace(c): // los espacios se ignoran
			i++
		case c == '#': // directivas como #include se saltan hasta el fin de linea
			for i < len(r) && r[i] != '\n' {
				i++
			}
		case c == '/' && i+1 < len(r) && r[i+1] == '/': // comentario de una linea
			for i < len(r) && r[i] != '\n' {
				i++
			}
		case c == '/' && i+1 < len(r) && r[i+1] == '*': // comentario de bloque
			i += 2
			for i+1 < len(r) && !(r[i] == '*' && r[i+1] == '/') { // busca el cierre del comentario
				i++
			}
			i += 2
		case c == '"' || c == '\'': // texto o caracter entre comillas
			quote := c
			i++
			for i < len(r) && r[i] != quote && r[i] != '\n' { // avanza hasta la comilla de cierre
				if r[i] == '\\' { // salta el caracter escapado
					i++
				}
				i++
			}
			i++
			if quote == '"' {
				out = append(out, "S") // cualquier texto cuenta igual
			} else {
				out = append(out, "C") // cualquier caracter cuenta igual
			}
		case unicode.IsDigit(c): // numero
			for i < len(r) && (unicode.IsDigit(r[i]) || unicode.IsLetter(r[i]) || r[i] == '.') {
				i++
			}
			out = append(out, "N") // cualquier numero cuenta igual
		case unicode.IsLetter(c) || c == '_': // palabra
			j := i
			for j < len(r) && (unicode.IsLetter(r[j]) || unicode.IsDigit(r[j]) || r[j] == '_') { // busca el final de la palabra
				j++
			}
			word := string(r[i:j])
			if keep[word] { // palabra clave se conserva
				out = append(out, word)
			} else {
				out = append(out, "V") // nombres de variables cuentan igual, asi renombrar no esconde la copia
			}
			i = j
		default: // operadores y simbolos
			if i+1 < len(r) && strings.Contains("<< >> == != <= >= && || ++ -- += -= *= /= %= ::", string(r[i:i+2])) { // operador de dos caracteres
				out = append(out, string(r[i:i+2]))
				i += 2
			} else {
				out = append(out, string(c)) // simbolo de un caracter
				i++
			}
		}
	}
	return out
}

// calcula las huellas de un codigo con el algoritmo de winnowing
func Fingerprints(tokens []string) map[uint64]bool {
	prints := map[uint64]bool{} // conjunto de huellas
	if len(tokens) < kgram { // codigo muy corto sin huellas
		return prints
	}
	hashes := make([]uint64, len(tokens)-kgram+1) // un hash por cada grupo de kgram tokens
	for i := range hashes {
		h := fnv.New64a()
		h.Write([]byte(strings.Join(tokens[i:i+kgram], " "))) // hash de los tokens unidos
		hashes[i] = h.Sum64()
	}
	if len(hashes) <= window { // pocos hashes, se guardan todos
		for _, h := range hashes {
			prints[h] = true
		}
		return prints
	}
	for i := 0; i+window <= len(hashes); i++ { // recorre cada ventana
		best := hashes[i]
		for _, h := range hashes[i+1 : i+window] { // busca el hash minimo de la ventana
			if h < best {
				best = h
			}
		}
		prints[best] = true // el minimo es la huella de esa ventana
	}
	return prints
}

// par de entregas parecidas con su puntaje
type Pair struct {
	A string `json:"a"` // primera entrega
	B string `json:"b"` // segunda entrega
	Score float64 `json:"score"` // similitud entre 0 y 1
}

// compara todos los codigos entre si y devuelve los pares con similitud mayor o igual a minScore
func Compare(docs map[string]string, minScore float64) []Pair {
	prints := map[string]map[uint64]bool{} // huellas de cada codigo
	common := map[uint64]int{} // en cuantos codigos aparece cada huella
	for id, code := range docs {
		p := Fingerprints(Tokenize(code))
		prints[id] = p
		for h := range p {
			common[h]++
		}
	}
	if len(docs) >= 4 { // con varias entregas se quitan las huellas que comparte la mitad o mas
		for id, p := range prints {
			kept := map[uint64]bool{}
			for h := range p {
				if common[h]*2 <= len(docs) { // huella poco comun, se conserva
					kept[h] = true
				}
			}
			prints[id] = kept
		}
	}
	ids := make([]string, 0, len(docs)) // entregas con suficientes huellas
	for id, p := range prints {
		if len(p) >= minPrints {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids) // orden fijo para que el resultado sea estable
	var out []Pair
	for i, a := range ids { // compara cada par una sola vez
		for _, b := range ids[i+1:] {
			shared := 0 // huellas en comun
			for h := range prints[a] {
				if prints[b][h] {
					shared++
				}
			}
			union := len(prints[a]) + len(prints[b]) - shared // huellas totales sin repetir
			if score := float64(shared) / float64(union); score >= minScore { // indice de Jaccard
				out = append(out, Pair{A: a, B: b, Score: score})
			}
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Score > out[j].Score }) // los mas parecidos primero
	return out
}
