package outbox

// Patron transaccional outbox mediante un trabajador en segundo plano que lee la tabla outbox y entrega los eventos a su destino.
import (
	"context"
	"log/slog"
	"time"
	"github.com/marlon/edu-trace/internal/auth"
)


// Source es la fuente de eventos pendientes en la tabla outbox
type Source interface {
	PendingOutbox(limit int) ([]auth.OutboxItem, error)
	Exclusive(ctx context.Context, name string, fn func()) // corre fn en una sola replica a la vez
}

// hacia donde se envian los eventos
type Sink interface {
	Deliver(ctx context.Context, it auth.OutboxItem) error
}

// el dispatcher 
type Dispatcher struct {
	src Source
	sink Sink
}

// inyecta la fuente de eventos y receptor de la entrega
func New(src Source, sink Sink) *Dispatcher {
	return &Dispatcher{src: src, sink: sink}
}

// bucle principal para ejecutarse en una go routine
func (d *Dispatcher) Run(ctx context.Context) {
	ticker := time.NewTicker(2 * time.Second) // sondeo periodico de 2 segundos para limpiar el ticker
	defer ticker.Stop()
	for {
		d.src.Exclusive(ctx, "outbox", func() { d.flush(ctx) }) // una sola replica entrega, asi no se duplica ni se desordena
		select {
		case <-ctx.Done(): // el servidor se apaga cancelando el contexto
			return
		case <-ticker.C:
		}
	}
}

// entrega los eventos pendientes en orden, se detiene en el primero que falle
func (d *Dispatcher) flush(ctx context.Context) {
	items, err := d.src.PendingOutbox(100) // hasta 100 eventos pendientes por ciclo para no saturar la memoria ni bloquear demasiado la base de datos
	if err != nil {
		slog.Error("leer outbox", "error", err)
		return
	}
	for _, it := range items { // recorre y entrega cada evento pendiente
		if err := d.sink.Deliver(ctx, it); err != nil { // entrega el evento al destino si falla se queda en la tabla outbox para reintentar en el siguiente ciclo 
			slog.Error("entregar evento del outbox", "id", it.ID, "error", err)
			return
		}
	}
}