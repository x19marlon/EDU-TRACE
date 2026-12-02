package ai

import (
	"context"
	"fmt"
	"log/slog"
	"strings"

	"github.com/marlon/edu-trace/internal/model"
)

// datos de las pistas graduadas
const (
	ModeHint = "pista" // modalidad de pista
	MaxHintLevel = 3 // nivel mas concreto que se puede pedir
	maxHintOutput = 2000 // caracteres maximos de salida del programa que se envian
)

// instrucciones para el modelo cuando el estudiante pide una pista
const systemPromptHint = `Eres el tutor de EduTrace para el curso Introducción a la Programación en C++. El estudiante pidió UNA pista para avanzar por su cuenta. Nunca escribas la solución ni el código corregido de su ejercicio.

Niveles de pista:
1. General: dile qué parte del problema o del programa conviene revisar, sin decir cuál es el error.
2. Más concreta: señala la zona del código (con números de línea) y la idea que falla, con una pregunta que lo guíe.
3. Muy concreta: explica con palabras qué debe cambiar, sin escribir el código corregido. Si ayuda, usa un ejemplo genérico distinto de su ejercicio.

Responde en español, de "tú", en máximo 80 palabras, sin títulos ni listas. Da solo la pista del nivel pedido y no repitas las pistas anteriores.`

// nombre de cada nivel tal como se le dice al modelo
var hintLevels = [MaxHintLevel + 1]string{"", "1 (general)", "2 (más concreta)", "3 (muy concreta)"}

// recorta un texto a n bytes y avisa que se recorto
func clip(s string, n int) string {
	if len(s) <= n { // cabe completo
		return s
	}
	return strings.ToValidUTF8(s[:n], "") + "\n[recortado]" // evita cortar un caracter con tilde a la mitad
}

// arma los mensajes que se le envian al modelo para pedir una pista
func (o *OllamaClient) hintMessages(req model.FeedbackRequest, statement string) []chatMessage {
	var b strings.Builder // mensaje del usuario
	if strings.TrimSpace(statement) != "" { // enunciado si lo hay
		b.WriteString("ENUNCIADO:\n" + clip(statement, 3000) + "\n\n")
	}
	b.WriteString("CÓDIGO DEL ESTUDIANTE:\n" + clip(numberLines(req.Code), 10000) + "\n\n") // codigo con numeros de linea
	switch {
	case !req.Compiled: // el codigo cambio desde la ultima compilacion
		b.WriteString("Todavía no compiló esta versión del código.\n")
	case !req.Success: // no compila, se envian los errores de g++
		b.WriteString("NO COMPILA. Mensajes de g++:\n" + clip(req.CompilerOutput, maxHintOutput) + "\n")
	default: // compila, se envian entrada, salida y pruebas
		if req.Stdin != "" {
			b.WriteString("Entrada:\n" + clip(req.Stdin, maxStdinChars) + "\n")
		}
		b.WriteString("Salida:\n" + clip(req.ProgramOutput, maxHintOutput) + "\n")
		if req.RunError != "" {
			b.WriteString("Error al ejecutar: " + req.RunError + "\n")
		}
		writeTests(&b, req.Tests) // resultados de los casos de prueba
	}
	for i, p := range req.Previous { // pistas anteriores para que no las repita
		fmt.Fprintf(&b, "\nPista %d que ya recibió: %s\n", i+1, clip(p, 600))
	}
	fmt.Fprintf(&b, "\nDa ahora la pista de nivel %s.", hintLevels[req.Level]) // nivel pedido
	return []chatMessage{{Role: "system", Content: systemPromptHint}, {Role: "user", Content: b.String()}}
}

// pide una pista al modelo y la va enviando por partes al estudiante, pasando por el filtro anti-solucion
func (o *OllamaClient) StreamHint(ctx context.Context, req model.FeedbackRequest, statement string, onToken func(string)) error {
	if req.Level < 1 || req.Level > MaxHintLevel { // nivel fuera de rango
		return fmt.Errorf("nivel de pista inválido: %d", req.Level)
	}
	messages := o.hintMessages(req, statement)
	if !o.fits(messages) { // el mensaje no cabe en el contexto del modelo
		return ErrPromptTooLong
	}
	guard := NewSolutionGuard(onToken, req.Code, statement) // filtro que oculta codigo que seria la solucion
	err := o.streamChat(ctx, messages, guard.Write) // envia y recibe la respuesta por partes
	guard.Close() // envia lo que quedo pendiente en el filtro
	if n := guard.Omitted(); n > 0 { // registra si el filtro oculto algo
		slog.Info("filtro anti-solución: código omitido en una pista", "fragmentos", n)
	}
	return err
}
