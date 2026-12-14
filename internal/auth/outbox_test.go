package auth

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"github.com/marlon/edu-trace/internal/model"
)

// entrega todo el outbox para que los avisos aparezcan en la campana, en produccion lo hace el dispatcher
func delivered(t *testing.T, s *Store) *Store {
	t.Helper()
	items, err := s.PendingOutbox(1000) // eventos pendientes
	if err != nil {
		t.Fatalf("leer outbox: %v", err)
	}
	for _, it := range items { // entrega cada evento
		if err := s.Deliver(context.Background(), it); err != nil {
			t.Fatalf("entregar evento %d: %v", it.ID, err)
		}
	}
	return s
}

func TestOutboxDeliversOnce(t *testing.T) {
	f := newClass(t)
	s := f.s
	mustNoErr(t, notify(s.db, f.ana.ID, NoticeCourseClosed, "aviso de prueba", "/cuenta"))
	if list, _ := s.Notifications(f.ana.ID); list.Unread != 0 {
		t.Fatalf("el aviso no debe llegar antes de entregar el outbox: %+v", list)
	}
	if list, _ := delivered(t, s).Notifications(f.ana.ID); list.Unread != 1 {
		t.Fatalf("el aviso debe llegar al entregar el outbox: %+v", list)
	}
	if list, _ := delivered(t, s).Notifications(f.ana.ID); list.Unread != 1 {
		t.Fatalf("un evento ya entregado no se repite: %+v", list)
	}
	mustNoErr(t, notify(s.db, "no-existe", NoticeCourseClosed, "aviso huerfano", ""))
	if items, _ := delivered(t, s).PendingOutbox(10); len(items) != 0 {
		t.Fatalf("un aviso para un usuario borrado se descarta sin trabar la cola: %+v", items)
	}
}

func TestOutboxCarriesRecipientAndDeletion(t *testing.T) {
	f := newClass(t)
	s := f.s
	mustNoErr(t, notify(s.db, f.ana.ID, NoticeCourseClosed, "aviso", "/cuenta"))
	items, err := s.PendingOutbox(10)
	mustNoErr(t, err)
	var ev model.NoticeEvent
	if len(items) != 1 || json.Unmarshal(items[0].Payload, &ev) != nil || ev.Email == "" || ev.Name == "" {
		t.Fatalf("el aviso lleva nombre y correo para el servicio de avisos: %+v", items)
	}
	delivered(t, s)
	mustNoErr(t, deleteUser(s.db, f.ana.ID))
	items, err = s.PendingOutbox(10)
	mustNoErr(t, err)
	if len(items) != 1 || items[0].Topic != model.TopicUserDeleted || !strings.Contains(string(items[0].Payload), f.ana.ID) {
		t.Fatalf("borrar la cuenta deja un evento user_deleted en el outbox: %+v", items)
	}
	delivered(t, s) // en modo local no hace nada pero se marca como entregado
	if items, _ = s.PendingOutbox(10); len(items) != 0 {
		t.Fatalf("el evento de borrado no traba la cola: %+v", items)
	}
}
