package handler

import (
	"errors"
	"net/http"

	"github.com/marlon/edu-trace/internal/auth"
	"github.com/marlon/edu-trace/internal/model"
)

// maneja las marcas de profesores y monitores sobre el codigo
type AnnotationsHandler struct {
	store *auth.Store // base de datos
}

// crea el manejador
func NewAnnotationsHandler(store *auth.Store) *AnnotationsHandler {
	return &AnnotationsHandler{store: store}
}

// crea una marca sobre una entrega
func (h *AnnotationsHandler) Create(w http.ResponseWriter, r *http.Request) {
	var in auth.AnnotationInput
	if !decodeJSONLimit(w, r, &in, 512*1024) { // hasta 512 KB porque los dibujos pesan
		return
	}
	a, err := h.store.AddAnnotation(auth.UserFrom(r.Context()), r.PathValue("id"), in) // guarda la marca
	if errors.Is(err, auth.ErrInvalidAnnotation) { // datos invalidos
		writeJSON(w, http.StatusBadRequest, model.ErrorResponse{Error: "la anotación no es válida: revisa las líneas, el comentario o el dibujo"})
		return
	}
	if err != nil {
		writeStoreErr(w, err, "guardar la anotación")
		return
	}
	writeJSON(w, http.StatusCreated, a) // devuelve la marca creada
}

// borra una marca
func (h *AnnotationsHandler) Delete(w http.ResponseWriter, r *http.Request) {
	if err := h.store.DeleteAnnotation(auth.UserFrom(r.Context()), r.PathValue("id")); err != nil {
		writeStoreErr(w, err, "eliminar la anotación")
		return
	}
	w.WriteHeader(http.StatusNoContent) // 204 sin cuerpo
}

// el monitor envia sus marcas al estudiante
func (h *AnnotationsHandler) Send(w http.ResponseWriter, r *http.Request) {
	n, at, err := h.store.SendMonitorAnnotations(auth.UserFrom(r.Context()), r.PathValue("id")) // marca como enviadas
	if err != nil {
		writeStoreErr(w, err, "enviar las anotaciones")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"sent": n, "sent_at": at}) // cuantas y cuando
}
