package batch_embed_contents_response

import (
	"github.com/altshiftab/utils_go/pkg/cloud/google_ai/gemini/types/content_embedding"
	"github.com/altshiftab/utils_go/pkg/cloud/google_ai/gemini/types/usage_metadata"
)

// BatchEmbedContentsResponse holds one embedding per request, in the order of the requests.
type BatchEmbedContentsResponse struct {
	Embeddings []*content_embedding.ContentEmbedding `json:"embeddings,omitzero"`
	// UsageMetadata is given by the models that count what they were sent; the older ones leave it out.
	UsageMetadata *usage_metadata.UsageMetadata `json:"usageMetadata,omitzero"`
}
