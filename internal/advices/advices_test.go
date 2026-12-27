package advices

import (
	"github.com/marlon/edu-trace/internal/pgdb/pgtest"
	"context"
	"encoding/json"
	"net/http/httptest"
	"testing"
	"time"
	"github.com/marlon/edu-trace/internal/model"
)

// levanta el servicio con una base temporal y devuelve el cliente y la base
func setup(t *testing.T) (*Client, *Store) {
	t.Helper()
	s, err := OpenStore(pgtest.NewDB(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	ts := httptest.NewServer(NewHandler(s, "clave", true))
	t.Cleanup(ts.Close)
	return NewClient(ts.URL, "clave"), s
}

// manda un aviso como lo haria el outbox del core
func sendNotice(t *testing.T, c *Client, id int64, userID, title string, at time.Time) {
	t.Helper()
	payload, _ := json.Marshal(model.NoticeEvent{UserID: userID, Name: "Ana", Email: "ana@x.co", Kind: "k", Title: title, Link: "/historial", CreatedAt: at})
	if err := c.Send(context.Background(), id, model.TopicNotice, payload); err != nil {
		t.Fatal(err)
	}
}

func TestNoticesFlow(t *testing.T) {
	c, _ := setup(t)
	ctx := context.Background()
	sendNotice(t, c, 1, "u1", "primero", time.Now())
	sendNotice(t, c, 1, "u1", "primero", time.Now()) // el core reintenta el mismo evento
	sendNotice(t, c, 2, "u1", "segundo", time.Now())
	list, err := c.List(ctx, "u1")
	if err != nil {
		t.Fatal(err)
	}
	if len(list.Items) != 2 || list.Unread != 2 || !list.Email || !list.EmailAvailable || list.Items[0].Title != "segundo" {
		t.Fatalf("un evento repetido no se duplica y el mas nuevo va primero: %+v", list)
	}
	if err := c.MarkRead(ctx, "u1", []int64{list.Items[1].ID}); err != nil {
		t.Fatal(err)
	}
	if err := c.MarkRead(ctx, "otro", nil); err != nil { // otro usuario no puede marcar los de u1
		t.Fatal(err)
	}
	if list, _ = c.List(ctx, "u1"); list.Unread != 1 {
		t.Fatalf("debe quedar uno sin leer: %+v", list)
	}
	if err := c.SetEmail(ctx, "u1", false); err != nil {
		t.Fatal(err)
	}
	if list, _ = c.List(ctx, "u1"); list.Email {
		t.Fatal("la preferencia de correo se guarda")
	}
	sendNotice(t, c, 3, "u1", "tercero", time.Now())
	if list, _ = c.List(ctx, "u1"); list.Email {
		t.Fatal("un aviso nuevo no reactiva el correo")
	}
	if items, err := c.Export(ctx, "u1"); err != nil || len(items) != 3 {
		t.Fatalf("exportación: %v %d", err, len(items))
	}
	if items, err := c.Export(ctx, "nadie"); err != nil || items == nil || len(items) != 0 {
		t.Fatalf("exportación vacía debe ser lista vacía: %v %v", err, items)
	}
}

func TestUserDeletedAndMail(t *testing.T) {
	c, s := setup(t)
	ctx := context.Background()
	old := time.Now().Add(-5 * time.Minute) // ya paso la espera de 2 minutos
	sendNotice(t, c, 1, "u1", "aviso", old)
	pending, err := s.PendingEmails(time.Now().Add(-2*time.Minute), time.Now().Add(-24*time.Hour), 10)
	if err != nil || len(pending) != 1 || pending[0].Email != "ana@x.co" || pending[0].Name != "Ana" {
		t.Fatalf("el correo sale con nombre y correo del evento: %v %+v", err, pending)
	}
	payload, _ := json.Marshal(model.UserDeletedEvent{UserID: "u1"})
	if err := c.Send(ctx, 2, model.TopicUserDeleted, payload); err != nil {
		t.Fatal(err)
	}
	if list, _ := c.List(ctx, "u1"); len(list.Items) != 0 {
		t.Fatalf("al borrar la cuenta se borran sus avisos: %+v", list)
	}
	if pending, _ = s.PendingEmails(time.Now(), time.Now().Add(-24*time.Hour), 10); len(pending) != 0 {
		t.Fatal("tampoco quedan correos pendientes")
	}
	if err := c.Send(ctx, 3, "tema_nuevo", []byte(`{}`)); err != nil {
		t.Fatalf("un tema desconocido no traba la cola: %v", err)
	}
}

func TestUnauthorizedAndDown(t *testing.T) {
	c, _ := setup(t)
	bad := NewClient(c.base, "otra")
	if _, err := bad.List(context.Background(), "u1"); err == nil {
		t.Fatal("con clave equivocada debe fallar")
	}
	if NewClient("http://127.0.0.1:1", "clave").Ping(context.Background()) == nil {
		t.Fatal("servicio caído debe fallar el ping")
	}
}

func TestBrokenEventDoesNotBlock(t *testing.T) {
	c, _ := setup(t)
	if err := c.Send(context.Background(), 1, model.TopicNotice, []byte(`{"user_id": 5}`)); err != nil {
		t.Fatalf("un evento dañado se ignora y no traba la cola: %v", err)
	}
}
