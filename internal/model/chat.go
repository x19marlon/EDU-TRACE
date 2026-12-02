package model

// ChatMessage represents a single message in the pedagogical chat conversation.
type ChatMessage struct {
	Role string `json:"role"` // "user" or "assistant"
	Content string `json:"content"` // Text of the message
}

// ChatRequest is the request payload for student-LLM interactive chat.
type ChatRequest struct {
	GroupID string `json:"group_id,omitempty"` // clase elegida: su curso elige los documentos de la materia
	AssignmentID string `json:"assignment_id,omitempty"` // Context of the current assignment
	Course string `json:"-"` // nombre del curso, resuelto por el servidor
	ExerciseID string `json:"exercise_id,omitempty"` // ejercicio de practica que se esta resolviendo
	Code string `json:"code,omitempty"` // Current student code
	Stdin string `json:"stdin,omitempty"` // Current input
	Messages []ChatMessage `json:"messages"` // Conversation history including the new user message
}
