package model

import "time"

// tipos de evento del outbox
const (
	TopicNotice = "notice" // aviso para la campana
	TopicUserDeleted = "user_deleted" // la cuenta se borro para que el servicio de avisos se borre
)

// aviso de la campana
type Notification struct {
	ID int64 `json:"id"` // numero
	Kind string `json:"kind"` // tipo
	Title string `json:"title"` // texto
	Link string `json:"link,omitempty"` // pagina a la que lleva
	CreatedAt time.Time `json:"created_at"` // fecha
	ReadAt *time.Time `json:"read_at,omitempty"` // cuando se leyo
}

// avisos del usuario para la campana
type NotificationList struct {
	Items []Notification `json:"items"` // ultimos avisos
	Unread int `json:"unread"` // sin leer
	Email bool `json:"email"` // recibe avisos por correo
	EmailAvailable bool `json:"email_available"` // el servidor puede enviar correos
}

// aviso guardado en el outbox, lleva nombre y correo para que el servicio de avisos no lea la base del core
type NoticeEvent struct {
	UserID string `json:"user_id"` // destinatario
	Name string `json:"name"` // nombre para el saludo del correo
	Email string `json:"email"` // correo del destinatario
	Kind string `json:"kind"` // tipo de aviso
	Title string `json:"title"` // texto
	Link string `json:"link,omitempty"` // pagina a la que lleva
	CreatedAt time.Time `json:"created_at"` // fecha de la accion que genero el aviso
}

// cuenta borrada, el servicio de avisos borra todo lo de ese usuario
type UserDeletedEvent struct {
	UserID string `json:"user_id"` // cuenta borrada
}