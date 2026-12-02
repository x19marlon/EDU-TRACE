package practice

import (
	_ "embed"
	"encoding/json"
	"fmt"

	"github.com/marlon/edu-trace/internal/model"
)

//go:embed ejercicios.json
var raw []byte

// ejercicio del banco de practica que se corrige solo
type Exercise struct {
	ID string `json:"id"` // identificador del ejercicio
	Title string `json:"title"` // titulo visible
	Topic string `json:"topic"` // tema del curso
	Level int `json:"level"` // nivel de dificultad
	Statement string `json:"statement"` // enunciado
	Tests []model.TestCase `json:"tests"` // casos de prueba con los que se corrige
}

// banco cargado al iniciar el programa y su indice por id
var bank, index = load()

// lee el json embebido, arma el indice y completa los datos de los casos de prueba
func load() ([]Exercise, map[string]int) {
	var list []Exercise
	if err := json.Unmarshal(raw, &list); err != nil { // convierte el json en la lista de ejercicios
		panic(fmt.Sprintf("ejercicios.json: %v", err)) // si el json esta mal el programa no arranca
	}
	index := map[string]int{} // posicion de cada ejercicio en la lista
	for i := range list {
		index[list[i].ID] = i
		for j := range list[i].Tests {
			list[i].Tests[j].ID = fmt.Sprintf("%s-%d", list[i].ID, j+1) // id del caso a partir del ejercicio
			list[i].Tests[j].Match = model.MatchExact // en practica la salida debe ser exacta
		}
	}
	return list, index
}

// busca un ejercicio por id
func Get(id string) (Exercise, bool) {
	i, ok := index[id]
	if !ok { // el ejercicio no existe
		return Exercise{}, false
	}
	return bank[i], true
}

// version del ejercicio que puede ver el estudiante, sin la entrada ni la salida de los casos ocultos
func (e Exercise) Public() Exercise {
	tests := make([]model.TestCase, len(e.Tests)) // copia de los casos para no tocar el banco
	for i, t := range e.Tests {
		if t.Hidden { // de los ocultos solo queda el nombre
			t = model.TestCase{ID: t.ID, Name: t.Name, Hidden: true}
		}
		tests[i] = t
	}
	e.Tests = tests
	return e
}

// devuelve todos los ejercicios en su version publica
func All() []Exercise {
	out := make([]Exercise, len(bank))
	for i, e := range bank {
		out[i] = e.Public()
	}
	return out
}
