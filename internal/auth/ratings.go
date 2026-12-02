package auth

import (
	"database/sql"
	"errors"
	"sort"
	"strings"
	"time"
)

// valoraciones de comprension y su meta
const (
	RatingReview = "revision" // valoracion de una revision devuelta
	maxRatingComments = 8 // comentarios que se muestran
	ComprehensionMinYes = 0.8 // al menos 80 por ciento entendio
	ComprehensionMaxNo = 0.1 // maximo 10 por ciento no entendio
	ComprehensionMinResponses = 20 // respuestas minimas para evaluar un taller
	VerdictMeets = "cumple" // cumple la meta
	VerdictFails = "no_cumple" // no la cumple
	VerdictTooFew = "pocas_respuestas" // no hay suficientes respuestas
)

var ErrInvalidRating = errors.New("la respuesta debe ser «si», «parcial» o «no»") // valoracion invalida

// valida el tipo de retroalimentacion y la respuesta
func validRating(kind, understood string) error {
	switch kind {
	case AIKindFormal, AIKindInformal, RatingReview: // tipos validos
	default:
		return ErrInvalidRating
	}
	switch understood {
	case "si", "parcial", "no": // respuestas validas
		return nil
	}
	return ErrInvalidRating
}

// el estudiante dice si entendio la revision devuelta de su entrega
func (s *Store) RateReview(studentID, submissionID, understood, comment string) error {
	if err := validRating(RatingReview, understood); err != nil {
		return err
	}
	var groupID string
	var assignmentID sql.NullString // taller que puede ser NULL
	err := s.db.QueryRow(`SELECT s.group_id, s.assignment_id FROM submissions s
		JOIN reviews r ON r.submission_id = s.id AND r.status = 'returned'
		WHERE s.id = ? AND s.student_id = ?`, submissionID, studentID).Scan(&groupID, &assignmentID) // solo su entrega y ya devuelta
	if errors.Is(err, sql.ErrNoRows) { // no es suya o no esta devuelta
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	_, err = s.db.Exec(`INSERT INTO feedback_ratings (at, kind, group_id, submission_id, student_id, understood, comment, assignment_id)
		VALUES (?, 'revision', ?, ?, ?, ?, ?, ?)
		ON CONFLICT(submission_id, student_id) WHERE submission_id IS NOT NULL
		DO UPDATE SET at = excluded.at, understood = excluded.understood, comment = excluded.comment`,
		fmtTime(time.Now()), groupID, submissionID, studentID, understood, strings.TrimSpace(comment), assignmentID) // si ya habia respondido se actualiza
	return err
}

// el estudiante valora una retroalimentacion inmediata de la IA
func (s *Store) RateInstant(studentID, kind, assignmentID, understood, comment string) error {
	if kind == RatingReview { // este tipo es solo para revisiones
		return ErrInvalidRating
	}
	if err := validRating(kind, understood); err != nil {
		return err
	}
	_, err := s.db.Exec(`INSERT INTO feedback_ratings (at, kind, group_id, assignment_id, student_id, understood, comment)
		SELECT ?, ?, a.group_id, a.id, ?, ?, ? FROM (SELECT 1) LEFT JOIN assignments a ON a.id = ?
			AND EXISTS (SELECT 1 FROM group_students gs WHERE gs.group_id = a.group_id AND gs.student_id = ?)`,
		fmtTime(time.Now()), kind, studentID, understood, strings.TrimSpace(comment), assignmentID, studentID) // la clase solo se guarda si el taller es de una clase suya
	return err
}

// conteo de respuestas
type RatingCount struct {
	Yes int `json:"si"` // entendio
	Partial int `json:"parcial"` // entendio en parte
	No int `json:"no"` // no entendio
}

// comentario de una valoracion
type RatingComment struct {
	At time.Time `json:"at"` // fecha
	Kind string `json:"kind"` // tipo
	Understood string `json:"understood"` // respuesta
	Comment string `json:"comment"` // comentario
}

// suma una respuesta al conteo
func (c *RatingCount) add(understood string) {
	switch understood {
	case "si":
		c.Yes++
	case "parcial":
		c.Partial++
	default:
		c.No++
	}
}

// total de respuestas
func (c RatingCount) total() int { return c.Yes + c.Partial + c.No }

// meta de comprension
type ComprehensionGoal struct {
	MinYes float64 `json:"min_si"` // minimo de si
	MaxNo float64 `json:"max_no"` // maximo de no
	MinResponses int `json:"min_respuestas"` // respuestas minimas
}

// comprension en un taller
type AssignmentComprehension struct {
	AssignmentID string `json:"assignment_id"` // taller
	Title string `json:"title"` // titulo
	RatingCount // conteo
	Total int `json:"total"` // total de respuestas
	Enough bool `json:"suficientes"` // alcanza las respuestas minimas
	Meets bool `json:"cumple"` // cumple la meta
}

// indicador de comprension de la clase
type Comprehension struct {
	Reviews RatingCount `json:"revisiones"` // de revisiones del profesor
	Instant RatingCount `json:"inmediata"` // de la IA inmediata
	Comments []RatingComment `json:"comentarios"` // ultimos comentarios
	Goal ComprehensionGoal `json:"meta"` // meta
	ByAssignment []AssignmentComprehension `json:"por_taller"` // por taller
	Verdict string `json:"veredicto"` // resultado general
}

// calcula la comprension de la clase por taller y el veredicto general
func (s *Store) comprehension(groupID string) (Comprehension, error) {
	c := Comprehension{Comments: []RatingComment{}, ByAssignment: []AssignmentComprehension{}, Verdict: VerdictTooFew,
		Goal: ComprehensionGoal{MinYes: ComprehensionMinYes, MaxNo: ComprehensionMaxNo, MinResponses: ComprehensionMinResponses}}
	rows, err := s.db.Query(`SELECT fr.at, fr.kind, fr.understood, fr.comment, COALESCE(fr.assignment_id, ''), COALESCE(a.title, '')
		FROM feedback_ratings fr LEFT JOIN assignments a ON a.id = fr.assignment_id
		WHERE fr.group_id = ? ORDER BY fr.at DESC`, groupID)
	if err != nil {
		return c, err
	}
	defer rows.Close()
	index := map[string]int{} // posicion de cada taller
	for rows.Next() {
		var rc RatingComment
		var at, assignmentID, title string
		if err := rows.Scan(&at, &rc.Kind, &rc.Understood, &rc.Comment, &assignmentID, &title); err != nil {
			return c, err
		}
		if rc.Kind == RatingReview { // valoracion de revision
			c.Reviews.add(rc.Understood)
		} else { // valoracion de la IA inmediata
			c.Instant.add(rc.Understood)
		}
		i, ok := index[assignmentID] // taller de la valoracion
		if !ok { // primera del taller
			if title == "" { // sin taller
				title = "Práctica libre"
			}
			i = len(c.ByAssignment)
			index[assignmentID] = i
			c.ByAssignment = append(c.ByAssignment, AssignmentComprehension{AssignmentID: assignmentID, Title: title})
		}
		c.ByAssignment[i].add(rc.Understood) // suma al taller
		if rc.Comment != "" && len(c.Comments) < maxRatingComments { // guarda los comentarios mas recientes
			rc.At = parseTime(at)
			c.Comments = append(c.Comments, rc)
		}
	}
	if err := rows.Err(); err != nil {
		return c, err
	}
	enough, meeting := 0, 0 // talleres con suficientes respuestas y cuantos cumplen
	for i := range c.ByAssignment {
		a := &c.ByAssignment[i]
		a.Total = a.total() // total del taller
		a.Enough = a.Total >= ComprehensionMinResponses // suficientes respuestas
		if a.Total > 0 {
			yes, no := float64(a.Yes)/float64(a.Total), float64(a.No)/float64(a.Total) // proporciones
			a.Meets = yes >= ComprehensionMinYes-1e-9 && no <= ComprehensionMaxNo+1e-9 // margen pequeño para errores de redondeo
		}
		if a.Enough {
			enough++
			if a.Meets {
				meeting++
			}
		}
	}
	switch {
	case enough == 0: // ningun taller con suficientes respuestas
		c.Verdict = VerdictTooFew
	case meeting == enough: // todos los evaluables cumplen
		c.Verdict = VerdictMeets
	default: // alguno no cumple
		c.Verdict = VerdictFails
	}
	sort.SliceStable(c.ByAssignment, func(i, j int) bool { return c.ByAssignment[i].Total > c.ByAssignment[j].Total }) // primero los talleres con mas respuestas
	return c, nil
}
