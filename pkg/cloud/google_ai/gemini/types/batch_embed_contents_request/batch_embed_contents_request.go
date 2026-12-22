package batch_embed_contents_request

import (
	"github.com/altshiftab/utils_go/pkg/cloud/google_ai/gemini/types/embed_content_request"
)

// BatchEmbedContentsRequest asks for the embeddings of several contents in one call.
// https://ai.google.dev/api/embeddings#method:-models.batchembedcontents
type BatchEmbedContentsRequest struct {
	Requests []*embed_content_request.EmbedContentRequest `json:"requests"`
}
