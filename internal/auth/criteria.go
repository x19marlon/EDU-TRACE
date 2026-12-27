package auth

import (
	"errors"
	"fmt"
	"math"
	"strings"
	"unicode/utf8"
)

// limites de la rubrica con puntajes
const (
	MaxCriteria = 10 // criterios maximos por taller
	maxCriterionName = 120 // caracteres maximos del nombre
	maxCriterionPoints = 100 // puntaje maximo de un criterio
)

// errores de la rubrica
var (
	ErrInvalidCriteria = errors.New("los criterios de evaluación no son válidos") // rubrica invalida
	ErrInvalidScore = errors.New("cada puntaje debe estar entre 0 y el máximo de su criterio") // puntaje fuera de rango
)

// criterio de evaluacion de un taller
type Criterion struct {
	ID string `json:"id"` // identificador
	Name string `json:"name"` // nombre del criterio
	Points float64 `json:"points"` // puntaje maximo
}

// criterio con el puntaje que le dio el profesor a una entrega
type ReviewCriterion struct {
	Criterion // datos del criterio
	Score *float64 `json:"score,omitempty"` // puntaje obtenido, nil si falta
}

// redondea a un decimal
func round1(v float64) float64 { return math.Round(v*10) / 10 }

// limpia y valida la lista de criterios que envia el profesor
func NormalizeCriteria(in []Criterion) ([]Criterion, error) {
	if len(in) > MaxCriteria { // demasiados criterios
		return nil, fmt.Errorf("%w: máximo %d criterios por taller", ErrInvalidCriteria, MaxCriteria)
	}
	out := make([]Criterion, 0, len(in))
	for i, c := range in {
		c.Name = strings.TrimSpace(c.Name) // quita espacios
		if c.Name == "" || utf8.RuneCountInString(c.Name) > maxCriterionName { // nombre vacio o largo
			return nil, fmt.Errorf("%w: el criterio %d necesita un nombre de hasta %d caracteres", ErrInvalidCriteria, i+1, maxCriterionName)
		}
		c.Points = round1(c.Points) // un decimal
		if math.IsNaN(c.Points) || c.Points <= 0 || c.Points > maxCriterionPoints { // puntaje fuera de rango
			return nil, fmt.Errorf("%w: el puntaje de «%s» debe ser mayor que 0 y hasta %d", ErrInvalidCriteria, c.Name, maxCriterionPoints)
		}
		c.ID = "" // el id lo asigna el servidor
		out = append(out, c)
	}
	return out, nil
}

// criterios de un taller en su orden
func assignmentCriteria(q querier, assignmentID string) ([]Criterion, error) {
	rows, err := q.Query(`SELECT id, name, points FROM assignment_criteria WHERE assignment_id = ? ORDER BY position`, assignmentID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Criterion{} // lista vacia en vez de nil
	for rows.Next() {
		var c Criterion
		if err := rows.Scan(&c.ID, &c.Name, &c.Points); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// reemplaza los criterios de un taller conservando los ids por posicion para no perder puntajes ya dados
func (s *Store) SetAssignmentCriteria(teacherID, assignmentID string, list []Criterion) ([]Criterion, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if err := s.ownedAssignment(tx, teacherID, assignmentID); err != nil { // el taller debe ser del profesor
		return nil, err
	}
	current, err := assignmentCriteria(tx, assignmentID) // criterios actuales
	if err != nil {
		return nil, err
	}
	out := make([]Criterion, len(list))
	for i, c := range list {
		if i < len(current) { // ya habia un criterio en esa posicion, se actualiza
			c.ID = current[i].ID // conserva el id
			if _, err := tx.Exec(`UPDATE assignment_criteria SET name = ?, points = ? WHERE id = ?`, c.Name, c.Points, c.ID); err != nil {
				return nil, err
			}
			if _, err := tx.Exec(`UPDATE review_criteria SET score = LEAST(score, ?) WHERE criterion_id = ?`, c.Points, c.ID); err != nil { // si bajo el maximo se recortan los puntajes dados
				return nil, err
			}
		} else { // criterio nuevo
			if c.ID, err = randomHex(12); err != nil {
				return nil, err
			}
			if _, err := tx.Exec(`INSERT INTO assignment_criteria (id, assignment_id, position, name, points) VALUES (?, ?, ?, ?, ?)`,
				c.ID, assignmentID, i, c.Name, c.Points); err != nil {
				return nil, err
			}
		}
		out[i] = c // criterio guardado
	}
	for _, c := range current[min(len(list), len(current)):] { // borra los criterios que sobran
		if _, err := tx.Exec(`DELETE FROM assignment_criteria WHERE id = ?`, c.ID); err != nil {
			return nil, err
		}
	}
	return out, tx.Commit()
}

// completa los criterios de cada taller
func (s *Store) attachCriteria(list []Assignment) error {
	for i := range list {
		c, err := assignmentCriteria(s.db, list[i].ID)
		if err != nil {
			return err
		}
		list[i].Criteria = c
	}
	return nil
}

// criterios del taller de una entrega con los puntajes que tiene
func reviewCriteria(q querier, submissionID string) ([]ReviewCriterion, error) {
	rows, err := q.Query(`SELECT c.id, c.name, c.points, rc.score FROM submissions s
		JOIN assignment_criteria c ON c.assignment_id = s.assignment_id
		LEFT JOIN review_criteria rc ON rc.criterion_id = c.id AND rc.submission_id = s.id
		WHERE s.id = ? ORDER BY c.position`, submissionID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ReviewCriterion{} // lista vacia en vez de nil
	for rows.Next() {
		var c ReviewCriterion
		var score *float64 // NULL si no se ha calificado
		if err := rows.Scan(&c.ID, &c.Name, &c.Points, &score); err != nil {
			return nil, err
		}
		c.Score = score
		out = append(out, c)
	}
	return out, rows.Err()
}

// guarda los puntajes por criterio de una entrega, nil no cambia nada
func saveCriteriaScores(q querier, submissionID string, scores map[string]float64) error {
	if scores == nil { // no se enviaron puntajes
		return nil
	}
	criteria, err := reviewCriteria(q, submissionID) // criterios validos de la entrega
	if err != nil {
		return err
	}
	for _, c := range criteria {
		v, ok := scores[c.ID] // puntaje enviado para ese criterio
		if !ok { // si no se envio se borra
			if _, err := q.Exec(`DELETE FROM review_criteria WHERE submission_id = ? AND criterion_id = ?`, submissionID, c.ID); err != nil {
				return err
			}
			continue
		}
		v = round1(v) // un decimal
		if math.IsNaN(v) || v < 0 || v > c.Points { // fuera de rango
			return fmt.Errorf("%w («%s» vale hasta %.1f)", ErrInvalidScore, c.Name, c.Points)
		}
		if _, err := q.Exec(`INSERT INTO review_criteria (submission_id, criterion_id, score) VALUES (?, ?, ?)
			ON CONFLICT(submission_id, criterion_id) DO UPDATE SET score = excluded.score`, submissionID, c.ID, v); err != nil { // inserta o actualiza
			return err
		}
	}
	return nil
}

// calcula la nota sobre max a partir de los puntajes, nil si falta alguno
func CriteriaGrade(list []ReviewCriterion, max float64) *float64 {
	var got, total float64 // puntos obtenidos y posibles
	for _, c := range list {
		if c.Score == nil { // falta calificar un criterio
			return nil
		}
		got += *c.Score
		total += c.Points
	}
	if total == 0 { // sin criterios
		return nil
	}
	g := round1(got / total * max) // regla de tres a la escala de notas
	return &g
}

// une la rubrica en texto con la lista de criterios para la IA
func criteriaText(rubric string, criteria []Criterion) string {
	if len(criteria) == 0 { // solo la rubrica en texto
		return rubric
	}
	var b strings.Builder
	b.WriteString(rubric)
	if rubric != "" {
		b.WriteString("\n")
	}
	b.WriteString("Criterios con puntaje:")
	for _, c := range criteria {
		fmt.Fprintf(&b, "\n- %s (%.1f puntos)", c.Name, c.Points) // un criterio por linea
	}
	return b.String()
}
