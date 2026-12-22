package embed_content_request

import (
	"github.com/altshiftab/utils_go/pkg/cloud/google_ai/gemini/types/content"
)

// EmbedContentRequest asks for the embedding of one content.
// https://ai.google.dev/api/embeddings#EmbedContentRequest
type EmbedContentRequest struct {
	// Model is the model's resource name, "models/<model>". Within a batch it
	// has to name the model the batch is sent to; the client fills it in where
	// it is left empty.
	Model   string           `json:"model"`
	Content *content.Content `json:"content"`
	// TaskType says what the embedding is for (SEMANTIC_SIMILARITY, CLUSTERING,
	// RETRIEVAL_DOCUMENT, ...). Not every model reads it.
	TaskType string `json:"taskType,omitzero"`
	Title    string `json:"title,omitzero"`
	// OutputDimensionality truncates the embedding to this many dimensions. A
	// truncated embedding is not of unit length.
	OutputDimensionality int `json:"outputDimensionality,omitzero"`
}

// NewText makes a request for the embedding of a text.
func NewText(text string) *EmbedContentRequest {
	return &EmbedContentRequest{Content: content.NewText("", text)}
}
