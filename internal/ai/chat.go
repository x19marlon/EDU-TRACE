package ai

import (
	"context"
	"fmt"
	"log/slog"
	"strings"

	"github.com/marlon/edu-trace/internal/model"
)

// instrucciones para el modelo en el chat, %s se reemplaza por los criterios del curso
const systemPromptChat = `Eres el tutor pedagógico inteligente de EduTrace para el curso universitario Introducción a la Programación en C++.
Tu propósito es guiar al estudiante mediante preguntas orientadoras, pistas conceptuales y analogías claras para que él mismo descubra cómo resolver su duda o problema.

REGLAS PEDAGÓGICAS ESTRICTAS:
1. NUNCA resuelvas directamente el problema del estudiante ni escribas la solución específica para su ejercicio o tarea.
2. Si tienes que mostrar código, DEBE SER ÚNICAMENTE UN EJEMPLO GENÉRICO o una analogía simplificada sobre una situación totalmente diferente.
   - Ejemplo PROHIBIDO: Si el estudiante pregunta cómo sumar los números impares en un arreglo en su tarea, no le des el for con arreglo[i]%%2 != 0.
   - Ejemplo PERMITIDO: Mostrar cómo funciona el operador módulo '%%' en un número entero aislado o cómo se itera un ciclo básico genérico.
3. No des la corrección inmediata. Haz preguntas que lleven al estudiante a reflexionar (método socrático).
4. Usa solo los temas del curso, en el orden de la lista de temas (variables y E/S, condicionales, ciclos, funciones, arreglos, matrices, estructuras, archivos de texto). No uses temas fuera del curso (punteros, memoria dinámica, clases, plantillas, STL avanzada). Cuando ayude, relaciona la duda con el RAE que desarrolla (por ejemplo, RAE 1 si no entiende el enunciado, RAE 4 si no logra pasar su idea a código).
5. Sé conciso, empático, motivador y claro en tus respuestas en español.
6. Cuando menciones código, escríbelo siempre entre comillas invertidas o en un bloque de código cpp, nunca suelto dentro de una frase.

CRITERIOS DEL CURSO:
%s`

// StreamChat envía la conversación del chat al modelo con el contexto del código y enunciado,
// garantizando la pedagogía orientada a ejemplos.
func (o *OllamaClient) StreamChat(ctx context.Context, req model.ChatRequest, statement string, onToken func(string)) error {
	var chatMsgs []chatMessage // mensajes que se envian al modelo

	// 1. System Prompt
	sysPrompt := fmt.Sprintf(systemPromptChat, o.courseDocs(req.Course)) // agrega los documentos de la materia
	chatMsgs = append(chatMsgs, chatMessage{
		Role: "system",
		Content: sysPrompt,
	})

	// 2. Context Prompt (Código actual, stdin y enunciado si existen)
	var ctxBuilder strings.Builder // texto con el contexto del editor
	ctxBuilder.WriteString("CONTEXTO ACTUAL DEL ESTUDIANTE EN EL EDITOR:\n")
	if strings.TrimSpace(statement) != "" { // enunciado del taller si lo hay
		ctxBuilder.WriteString("\n--- ENUNCIADO DEL TALLER ---\n" + statement + "\n")
	}
	if strings.TrimSpace(req.Code) != "" { // codigo actual del estudiante
		codeNumbered := numberLines(req.Code) // con numeros de linea para que el modelo pueda citarlas
		if len(codeNumbered) > 10000 { // recorta codigos muy largos
			codeNumbered = codeNumbered[:10000] + "\n... [código truncado]"
		}
		ctxBuilder.WriteString("\n--- CÓDIGO FUENTE ACTUAL DEL ESTUDIANTE (C++) ---\n" + codeNumbered + "\n")
	}
	if strings.TrimSpace(req.Stdin) != "" { // entrada estandar si la hay
		stdinVal := req.Stdin
		if len(stdinVal) > maxStdinChars { // recorta entradas muy largas
			stdinVal = stdinVal[:maxStdinChars] + "..."
		}
		ctxBuilder.WriteString("\n--- ENTRADA ESTÁNDAR (STDIN) ACTUAL ---\n" + stdinVal + "\n")
	}
	ctxBuilder.WriteString("\nRecuerda: Si el estudiante te pide resolver su código o corregir su error, NO le des la respuesta directa; guíalo con pistas y sólo con ejemplos genéricos distintos a su ejercicio.")

	chatMsgs = append(chatMsgs, chatMessage{
		Role: "system",
		Content: ctxBuilder.String(),
	})

	// 3. Conversation Messages
	// El filtro compara la respuesta con lo que aportó el estudiante. Los mensajes
	// "assistant" no cuentan: los envía el navegador y se pueden falsificar.
	texts := []string{statement} // textos que aporto el estudiante
	for _, m := range req.Messages { // recorre la conversacion
		role := m.Role
		if role != "user" && role != "assistant" { // cualquier otro rol se trata como usuario para que no se haga pasar por system
			role = "user"
		}
		if role == "user" {
			texts = append(texts, m.Content)
		}
		chatMsgs = append(chatMsgs, chatMessage{
			Role: role,
			Content: m.Content,
		})
	}

	guard := NewSolutionGuard(onToken, req.Code, texts...) // filtro anti-solucion
	err := o.streamChat(ctx, chatMsgs, guard.Write) // envia la conversacion y recibe la respuesta por partes
	guard.Close() // envia lo pendiente
	if n := guard.Omitted(); n > 0 { // registra si se oculto codigo
		slog.Info("filtro anti-solución: código omitido en el chat", "fragmentos", n)
	}
	return err
}
