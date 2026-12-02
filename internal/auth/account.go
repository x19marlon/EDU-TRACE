package auth

import (
	"crypto/rand"
	"database/sql"
	"errors"
	"math/big"
	"strings"
	"time"
)

// datos del codigo de restablecimiento que genera el profesor
const (
	ResetCodeTTL = 24 * time.Hour // el codigo vence en 24 horas
	AuditResetCode = "codigo_restablecimiento" // tipo de registro en la bitacora
)

var ErrInvalidRecovery = errors.New("el email o el código de recuperación no son correctos") // no dice cual de los dos fallo

// el profesor genera un codigo de un solo uso para que un estudiante de su clase restablezca la contraseña
func (s *Store) IssueResetCode(teacherID, groupID, studentID string) (string, time.Time, error) {
	tx, err := s.db.Begin() // todo en una transaccion
	if err != nil {
		return "", time.Time{}, err
	}
	defer tx.Rollback() // deshace si algo falla antes del commit
	if _, err := s.ownedGroup(tx, teacherID, groupID); err != nil { // la clase debe ser del profesor
		return "", time.Time{}, err
	}
	var name string
	err = tx.QueryRow(`SELECT u.name FROM group_students gs JOIN users u ON u.id = gs.student_id
		WHERE gs.group_id = ? AND gs.student_id = ?`, groupID, studentID).Scan(&name) // el estudiante debe estar en la clase
	if errors.Is(err, sql.ErrNoRows) { // no esta inscrito
		return "", time.Time{}, ErrNotFound
	}
	if err != nil {
		return "", time.Time{}, err
	}
	code, err := newRecoveryCode() // codigo nuevo
	if err != nil {
		return "", time.Time{}, err
	}
	hash, err := HashPassword(NormalizeRecoveryCode(code)) // se guarda solo el hash
	if err != nil {
		return "", time.Time{}, err
	}
	expires := time.Now().UTC().Add(ResetCodeTTL) // vencimiento
	if _, err := tx.Exec(`UPDATE users SET reset_hash = ?, reset_expires_at = ? WHERE id = ?`, hash, fmtTime(expires), studentID); err != nil { // guarda el hash en la cuenta del estudiante
		return "", time.Time{}, err
	}
	if err := logAudit(tx, teacherID, AuditResetCode, groupID, "", "Generó un código para restablecer la contraseña de "+name); err != nil { // deja constancia en la bitacora
		return "", time.Time{}, err
	}
	if err := notify(tx, studentID, NoticeResetCode, "Tu profesor generó un código para restablecer tu contraseña. Si no lo pediste, avísale.", "/cuenta"); err != nil { // avisa al estudiante
		return "", time.Time{}, err
	}
	return code, expires, tx.Commit() // el codigo en claro solo lo ve el profesor una vez
}

// genera un codigo de 12 caracteres en grupos de 4, como ABCD-EFGH-JKLM
func newRecoveryCode() (string, error) {
	var b strings.Builder
	for i := 0; i < 12; i++ { // 12 caracteres
		if i > 0 && i%4 == 0 { // guion cada 4
			b.WriteByte('-')
		}
		n, err := rand.Int(rand.Reader, big.NewInt(int64(len(joinAlphabet)))) // posicion aleatoria segura
		if err != nil {
			return "", err
		}
		b.WriteByte(joinAlphabet[n.Int64()]) // mismo alfabeto que los codigos de clase, sin letras confusas
	}
	return b.String(), nil
}

// quita espacios y guiones y pasa a mayusculas para comparar
func NormalizeRecoveryCode(code string) string {
	return strings.NewReplacer(" ", "", "-", "").Replace(strings.ToUpper(strings.TrimSpace(code)))
}

// genera el codigo de recuperacion personal del usuario y guarda su hash
func (s *Store) NewRecoveryCode(userID string) (string, error) {
	code, err := newRecoveryCode() // codigo nuevo
	if err != nil {
		return "", err
	}
	hash, err := HashPassword(NormalizeRecoveryCode(code)) // hash del codigo
	if err != nil {
		return "", err
	}
	if err := affected(s.db.Exec(`UPDATE users SET recovery_hash = ? WHERE id = ?`, hash, userID)); err != nil { // reemplaza el codigo anterior
		return "", err
	}
	return code, nil
}

// cambia la contraseña si la actual es correcta
func (s *Store) ChangePassword(userID, current, next string) error {
	var hash string
	err := s.db.QueryRow(`SELECT password_hash FROM users WHERE id = ?`, userID).Scan(&hash) // hash actual
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	if !CheckPassword(current, hash) { // la contraseña actual no coincide
		return ErrInvalidCredentials
	}
	newHash, err := HashPassword(next) // hash de la nueva
	if err != nil {
		return err
	}
	return affected(s.db.Exec(`UPDATE users SET password_hash = ? WHERE id = ?`, newHash, userID)) // guarda la nueva
}

// cierra todas las sesiones del usuario menos la actual
func (s *Store) DeleteOtherSessions(userID, keepToken string) error {
	_, err := s.db.Exec(`DELETE FROM sessions WHERE user_id = ? AND token_hash != ?`, userID, hashToken(keepToken))
	return err
}

// compara un codigo con su hash tardando lo mismo aunque no haya hash
func checkCode(code, hash string) bool {
	if hash == "" { // no hay codigo guardado
		CheckPassword(code, dummyHash) // gasta el mismo tiempo para no revelar nada
		return false
	}
	return CheckPassword(code, hash)
}

// restablece la contraseña con el codigo personal o el que genero el profesor, y entrega un codigo personal nuevo
func (s *Store) RecoverAccount(email, code, newPassword string) (*User, string, error) {
	u, err := scanUser(s.db.QueryRow(`SELECT `+userCols+` FROM users u WHERE u.email = ?`, normalizeEmail(email))) // busca la cuenta
	if errors.Is(err, sql.ErrNoRows) { // no existe, igual se gasta el tiempo de dos comparaciones
		CheckPassword(code, dummyHash)
		CheckPassword(code, dummyHash)
		return nil, "", ErrInvalidRecovery
	}
	if err != nil {
		return nil, "", err
	}
	var resetHash string // hash del codigo del profesor
	var resetExpires sql.NullString // vencimiento del codigo del profesor
	if err := s.db.QueryRow(`SELECT reset_hash, reset_expires_at FROM users WHERE id = ?`, u.ID).Scan(&resetHash, &resetExpires); err != nil {
		return nil, "", err
	}
	if t := timePtr(resetExpires); t == nil || time.Now().After(*t) { // si vencio no sirve
		resetHash = ""
	}
	normalized := NormalizeRecoveryCode(code) // codigo sin guiones ni espacios
	personal := checkCode(normalized, u.RecoveryHash) // coincide con el codigo personal
	issued := checkCode(normalized, resetHash) // coincide con el codigo del profesor
	if !personal && !issued { // ninguno coincide
		return nil, "", ErrInvalidRecovery
	}
	passwordHash, err := HashPassword(newPassword) // hash de la nueva contraseña
	if err != nil {
		return nil, "", err
	}
	next, err := newRecoveryCode() // nuevo codigo personal, el anterior ya se uso
	if err != nil {
		return nil, "", err
	}
	recoveryHash, err := HashPassword(NormalizeRecoveryCode(next)) // hash del nuevo codigo
	if err != nil {
		return nil, "", err
	}
	tx, err := s.db.Begin() // cambios en una transaccion
	if err != nil {
		return nil, "", err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`UPDATE users SET password_hash = ?, recovery_hash = ?, reset_hash = '', reset_expires_at = NULL WHERE id = ?`, passwordHash, recoveryHash, u.ID); err != nil { // guarda contraseña y codigo nuevos y anula el del profesor
		return nil, "", err
	}
	if _, err := tx.Exec(`DELETE FROM sessions WHERE user_id = ?`, u.ID); err != nil { // cierra todas las sesiones abiertas
		return nil, "", err
	}
	if err := tx.Commit(); err != nil {
		return nil, "", err
	}
	u.PasswordHash, u.RecoveryHash = passwordHash, recoveryHash // actualiza la copia en memoria
	return u, next, nil
}
