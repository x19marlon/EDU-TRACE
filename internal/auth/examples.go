package auth

import "time"

// GroupExampleIDs devuelve los ejemplos de sintaxis que el docente activó en su clase.
func (s *Store) GroupExampleIDs(teacherID, groupID string) ([]string, error) {
	if _, err := s.ownedGroup(s.db, teacherID, groupID); err != nil { // la clase debe ser del profesor
		return nil, err
	}
	return s.groupExampleIDs(groupID)
}

// ids de los ejemplos activos de una clase
func (s *Store) groupExampleIDs(groupID string) ([]string, error) {
	rows, err := s.db.Query(`SELECT example_id FROM group_examples WHERE group_id = ?`, groupID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	ids := []string{} // lista vacia en vez de nil
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// SetGroupExamples agrega o quita ejemplos de la clase. Es idempotente, para que dos
// docentes de la misma materia no se pisen al cambiar ejemplos distintos.
func (s *Store) SetGroupExamples(teacherID, groupID string, ids []string, enabled bool) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := s.ownedGroup(tx, teacherID, groupID); err != nil { // la clase debe ser del profesor
		return err
	}
	now := fmtTime(time.Now()) // fecha en que se agrega
	for _, id := range ids {
		if enabled { // activar
			_, err = tx.Exec(`INSERT INTO group_examples (group_id, example_id, added_at) VALUES (?, ?, ?) ON CONFLICT DO NOTHING`, groupID, id, now) // si ya estaba no pasa nada
		} else { // desactivar
			_, err = tx.Exec(`DELETE FROM group_examples WHERE group_id = ? AND example_id = ?`, groupID, id)
		}
		if err != nil {
			return err
		}
	}
	return tx.Commit()
}

// LearnerGroupExamples son los ejemplos que el docente dejó en una clase del estudiante.
type LearnerGroupExamples struct {
	ID         string // id de la clase
	Name       string // nombre de la clase
	CourseName string // nombre de la materia
	ExampleIDs []string // ejemplos activos
}

// LearnerExamples devuelve las clases del estudiante, o las que acompaña como monitor,
// con los ejemplos que su docente activó. Incluye las clases que aún no tienen ninguno.
func (s *Store) LearnerExamples(learnerID string) ([]LearnerGroupExamples, error) {
	rows, err := s.db.Query(`SELECT g.id, g.name, c.name FROM class_groups g
		JOIN courses c ON c.id = g.course_id
		WHERE g.id IN (SELECT group_id FROM group_students WHERE student_id = ?)
			OR g.id IN (SELECT group_id FROM group_monitors WHERE monitor_id = ?)
		ORDER BY c.name, g.name`, learnerID, learnerID)
	if err != nil {
		return nil, err
	}
	out := []LearnerGroupExamples{} // clases encontradas
	for rows.Next() {
		var g LearnerGroupExamples
		if err := rows.Scan(&g.ID, &g.Name, &g.CourseName); err != nil {
			rows.Close() // cierra la consulta antes de hacer otras
			return nil, err
		}
		out = append(out, g)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for i := range out { // agrega los ejemplos de cada clase
		if out[i].ExampleIDs, err = s.groupExampleIDs(out[i].ID); err != nil {
			return nil, err
		}
	}
	return out, nil
}
