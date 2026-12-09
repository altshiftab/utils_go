package bucket_list

import (
	"github.com/altshiftab/utils_go/pkg/cloud/gcp/cloud_storage/types/bucket"
)

// BucketList is a page of a project's buckets, as buckets.list returns it.
type BucketList struct {
	Kind          string           `json:"kind,omitzero"`
	Items         []*bucket.Bucket `json:"items,omitzero"`
	NextPageToken string           `json:"nextPageToken,omitzero"`
}
