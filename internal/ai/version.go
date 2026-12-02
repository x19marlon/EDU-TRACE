package ai

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
)

// calcula una version corta de los prompts, si cambia cualquier prompt o documento del curso cambia la version
func promptVersion(syllabus string) string {
	h := sha256.New() // hash de todos los textos que recibe el modelo
	for _, part := range []string{systemPromptFormal, systemPromptInformal, systemPromptChat, systemPromptReview,
		systemPromptAnalysis, verifyBlock, rulesBlock, string(reviewSchema), strings.Join(sectionTitles[:], "|"), syllabus} {
		h.Write([]byte(part)) // agrega cada prompt al hash
		h.Write([]byte{0}) // separador entre prompts
	}
	return hex.EncodeToString(h.Sum(nil))[:8] // primeros 8 caracteres en hexadecimal
}

// nombre del modelo que se usa, se guarda con cada propuesta
func (o *OllamaClient) Model() string { return o.cfg.OllamaModel }

// version de los prompts, se guarda con cada propuesta
func (o *OllamaClient) PromptVersion() string { return o.prompt }
