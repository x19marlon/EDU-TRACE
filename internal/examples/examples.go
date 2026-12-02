package examples

import (
	_ "embed"
	"encoding/json"
	"fmt"
)

//go:embed ejemplos.json
var raw []byte

// Example es un ejemplo de sintaxis del catálogo. Output es la salida real del programa
// con Stdin como entrada: la prueba del paquete comprueba que siga siendo cierta.
type Example struct {
	ID          string `json:"id"` // identificador del ejemplo
	Topic       string `json:"topic"` // tema del curso al que pertenece
	Title       string `json:"title"` // titulo visible
	Explanation string `json:"explanation"` // explicacion del ejemplo
	Code        string `json:"code"` // codigo C++ del ejemplo
	Stdin       string `json:"stdin"` // entrada con la que se prueba
	Output      string `json:"output"` // salida esperada
}

// catalogo cargado al iniciar el programa y su indice por id
var catalog, index = load()

// lee el archivo json embebido y arma el indice de ids
func load() ([]Example, map[string]bool) {
	var list []Example
	if err := json.Unmarshal(raw, &list); err != nil { // convierte el json en la lista de ejemplos
		panic(fmt.Sprintf("ejemplos.json: %v", err)) // si el json esta mal el programa no arranca
	}
	index := map[string]bool{} // conjunto de ids que existen
	for _, e := range list {
		index[e.ID] = true
	}
	return list, index
}

// All devuelve el catálogo en el orden en que se ven los temas en el curso.
func All() []Example {
	return append([]Example(nil), catalog...) // copia para que nadie modifique el catalogo original
}

// Exists indica si el id corresponde a un ejemplo del catálogo.
func Exists(id string) bool {
	return index[id]
}

// Filter devuelve, en el orden del catálogo, los ejemplos con esos ids. Ignora los
// que ya no estén en el catálogo.
func Filter(ids []string) []Example {
	wanted := make(map[string]bool, len(ids)) // conjunto con los ids pedidos
	for _, id := range ids {
		wanted[id] = true
	}
	out := []Example{} // lista vacia en vez de nil para que el json sea []
	for _, e := range catalog { // recorre en el orden del catalogo
		if wanted[e.ID] {
			out = append(out, e)
		}
	}
	return out
}
