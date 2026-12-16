package cloud_storage

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/v2"
	"errors"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/altshiftab/utils_go/pkg/cloud/gcp/cloud_storage/cloud_storage_config"
	"github.com/altshiftab/utils_go/pkg/cloud/gcp/cloud_storage/types/bucket"
	"github.com/altshiftab/utils_go/pkg/cloud/gcp/cloud_storage/types/bucket_list"
	"github.com/altshiftab/utils_go/pkg/cloud/gcp/cloud_storage/types/object"
	"github.com/altshiftab/utils_go/pkg/cloud/gcp/cloud_storage/types/object_list"
	"github.com/altshiftab/utils_go/pkg/cloud/gcp/cloud_storage/types/signer"
	altshiftErrors "github.com/altshiftab/utils_go/pkg/errors"
	"github.com/altshiftab/utils_go/pkg/errors/types/empty_error"
	"github.com/altshiftab/utils_go/pkg/errors/types/nil_error"
	altshiftHttpErrors "github.com/altshiftab/utils_go/pkg/http/errors"
	"github.com/altshiftab/utils_go/pkg/http/types/fetch_config"
	altshiftHttpUtils "github.com/altshiftab/utils_go/pkg/http/utils"
)

const Domain = "storage.googleapis.com"

// altMedia is the value of the alt parameter that asks for an object's content rather than its metadata.
const altMedia = "media"

var defaultBaseUrl = &url.URL{
	Scheme: "https",
	Host:   Domain,
}

type Client struct {
	baseUrl       *url.URL
	uploadBaseUrl *url.URL
	config        *cloud_storage_config.Config
}

func NewClient(options ...cloud_storage_config.Option) *Client {
	config := cloud_storage_config.New(options...)
	baseUrl := config.BaseUrl
	if baseUrl == nil {
		baseUrl = defaultBaseUrl
	}
	u := *baseUrl
	u.Path = "/storage/v1/"

	uploadU := *baseUrl
	uploadU.Path = "/upload/storage/v1/"

	return &Client{baseUrl: &u, uploadBaseUrl: &uploadU, config: config}
}

// InsertBucket creates a new bucket in the specified project.
func (c *Client) InsertBucket(ctx context.Context, project string, bucketConfig *bucket.Bucket, options ...fetch_config.Option) (*bucket.Bucket, error) {
	if project == "" {
		return nil, altshiftErrors.NewWithTrace(empty_error.New("project"))
	}

	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("context err: %w", err)
	}

	if bucketConfig == nil {
		return nil, altshiftErrors.NewWithTrace(nil_error.New("bucket config"))
	}

	u := *c.baseUrl
	u.Path += "b"
	u.RawQuery = url.Values{"project": {project}}.Encode()
	urlString := u.String()

	options = slices.Concat(c.config.FetchOptions, options, []fetch_config.Option{fetch_config.WithMethod(http.MethodPost)})
	_, createdBucket, err := altshiftHttpUtils.FetchJsonWithBody[*bucket.Bucket](ctx, urlString, bucketConfig, options...)
	if err != nil {
		return nil, altshiftErrors.New(fmt.Errorf("fetch json with body: %w", err), urlString)
	}

	if createdBucket == nil {
		return nil, altshiftErrors.NewWithTrace(nil_error.New("createdBucket"))
	}

	return createdBucket, nil
}

// PatchBucket updates an existing bucket using patch semantics.
func (c *Client) PatchBucket(ctx context.Context, bucketName string, bucketConfig *bucket.Bucket, options ...fetch_config.Option) (*bucket.Bucket, error) {
	if bucketName == "" {
		return nil, altshiftErrors.NewWithTrace(empty_error.New("bucket name"))
	}

	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("context err: %w", err)
	}

	if bucketConfig == nil {
		return nil, altshiftErrors.NewWithTrace(nil_error.New("bucket config"))
	}

	u := *c.baseUrl
	u.RawPath = u.Path + "b/" + url.PathEscape(bucketName)
	u.Path += "b/" + bucketName
	urlString := u.String()

	options = slices.Concat(c.config.FetchOptions, options, []fetch_config.Option{fetch_config.WithMethod(http.MethodPatch)})
	_, patchedBucket, err := altshiftHttpUtils.FetchJsonWithBody[*bucket.Bucket](ctx, urlString, bucketConfig, options...)
	if err != nil {
		return nil, altshiftErrors.New(fmt.Errorf("fetch json with body: %w", err), urlString)
	}

	if patchedBucket == nil {
		return nil, altshiftErrors.NewWithTrace(nil_error.New("patchedBucket"))
	}

	return patchedBucket, nil
}

// PatchObject updates an object's metadata using patch semantics.
func (c *Client) PatchObject(ctx context.Context, bucketName string, objectName string, objectConfig *object.Object, options ...fetch_config.Option) (*object.Object, error) {
	if bucketName == "" {
		return nil, altshiftErrors.NewWithTrace(empty_error.New("bucket name"))
	}
	if objectName == "" {
		return nil, altshiftErrors.NewWithTrace(empty_error.New("object name"))
	}

	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("context err: %w", err)
	}

	if objectConfig == nil {
		return nil, altshiftErrors.NewWithTrace(nil_error.New("object config"))
	}

	u := *c.baseUrl
	u.RawPath = u.Path + "b/" + url.PathEscape(bucketName) + "/o/" + url.PathEscape(objectName)
	u.Path += "b/" + bucketName + "/o/" + objectName
	urlString := u.String()

	options = slices.Concat(c.config.FetchOptions, options, []fetch_config.Option{fetch_config.WithMethod(http.MethodPatch)})
	_, patchedObject, err := altshiftHttpUtils.FetchJsonWithBody[*object.Object](ctx, urlString, objectConfig, options...)
	if err != nil {
		return nil, altshiftErrors.New(fmt.Errorf("fetch json with body: %w", err), urlString)
	}

	if patchedObject == nil {
		return nil, altshiftErrors.NewWithTrace(nil_error.New("patchedObject"))
	}

	return patchedObject, nil
}

// GetObject retrieves an object's metadata.
func (c *Client) GetObject(ctx context.Context, bucketName string, objectName string, options ...fetch_config.Option) (*object.Object, error) {
	if bucketName == "" {
		return nil, altshiftErrors.NewWithTrace(empty_error.New("bucket name"))
	}
	if objectName == "" {
		return nil, altshiftErrors.NewWithTrace(empty_error.New("object name"))
	}

	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("context err: %w", err)
	}

	u := *c.baseUrl
	u.RawPath = u.Path + "b/" + url.PathEscape(bucketName) + "/o/" + url.PathEscape(objectName)
	u.Path += "b/" + bucketName + "/o/" + objectName
	urlString := u.String()

	options = slices.Concat(c.config.FetchOptions, options)
	_, obj, err := altshiftHttpUtils.FetchJson[*object.Object](ctx, urlString, options...)
	if err != nil {
		return nil, altshiftErrors.New(fmt.Errorf("fetch json: %w", err), urlString)
	}

	if obj == nil {
		return nil, altshiftErrors.NewWithTrace(nil_error.New("obj"))
	}

	return obj, nil
}

// DownloadObject downloads an object's content.
func (c *Client) DownloadObject(ctx context.Context, bucketName string, objectName string, options ...fetch_config.Option) ([]byte, error) {
	if bucketName == "" {
		return nil, altshiftErrors.NewWithTrace(empty_error.New("bucket name"))
	}
	if objectName == "" {
		return nil, altshiftErrors.NewWithTrace(empty_error.New("object name"))
	}

	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("context err: %w", err)
	}

	u := *c.baseUrl
	u.RawPath = u.Path + "b/" + url.PathEscape(bucketName) + "/o/" + url.PathEscape(objectName)
	u.Path += "b/" + bucketName + "/o/" + objectName
	u.RawQuery = url.Values{"alt": {altMedia}}.Encode()
	urlString := u.String()

	options = slices.Concat(c.config.FetchOptions, options)
	_, responseBody, err := altshiftHttpUtils.Fetch(ctx, urlString, options...)
	if err != nil {
		return nil, altshiftErrors.New(fmt.Errorf("fetch: %w", err), urlString)
	}

	return responseBody, nil
}

// DownloadObjectGeneration downloads the content of one generation of an object, as GetObject named it. Read together,
// the two are a consistent read: the content is what that generation holds, never a later write's. A generation
// replaced since, in a bucket that keeps no old ones, fails with a Non2xxStatusCodeError with status 404.
func (c *Client) DownloadObjectGeneration(
	ctx context.Context,
	bucketName string,
	objectName string,
	generation int64,
	options ...fetch_config.Option,
) ([]byte, error) {
	if bucketName == "" {
		return nil, altshiftErrors.NewWithTrace(empty_error.New("bucket name"))
	}
	if objectName == "" {
		return nil, altshiftErrors.NewWithTrace(empty_error.New("object name"))
	}
	if generation <= 0 {
		return nil, altshiftErrors.NewWithTrace(
			fmt.Errorf("%w: generation %d is not positive", altshiftErrors.ErrValidationError, generation),
		)
	}

	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("context err: %w", err)
	}

	u := *c.baseUrl
	u.RawPath = u.Path + "b/" + url.PathEscape(bucketName) + "/o/" + url.PathEscape(objectName)
	u.Path += "b/" + bucketName + "/o/" + objectName
	u.RawQuery = url.Values{"alt": {altMedia}, "generation": {strconv.FormatInt(generation, 10)}}.Encode()
	urlString := u.String()

	options = slices.Concat(c.config.FetchOptions, options)
	_, responseBody, err := altshiftHttpUtils.Fetch(ctx, urlString, options...)
	if err != nil {
		return nil, altshiftErrors.New(fmt.Errorf("fetch: %w", err), urlString)
	}

	return responseBody, nil
}

// ListBuckets lists a page of the buckets in a project. Use the query parameter for prefix,
// maxResults, pageToken and the other parameters of buckets.list; project is set from the argument,
// and the query is not changed.
func (c *Client) ListBuckets(ctx context.Context, project string, query url.Values, options ...fetch_config.Option) (*bucket_list.BucketList, error) {
	if project == "" {
		return nil, altshiftErrors.NewWithTrace(empty_error.New("project"))
	}

	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("context err: %w", err)
	}

	values := url.Values{}
	for key, value := range query {
		values[key] = slices.Clone(value)
	}
	values.Set("project", project)

	u := *c.baseUrl
	u.Path += "b"
	u.RawQuery = values.Encode()
	urlString := u.String()

	_, list, err := altshiftHttpUtils.FetchJson[*bucket_list.BucketList](ctx, urlString, slices.Concat(c.config.FetchOptions, options)...)
	if err != nil {
		return nil, altshiftErrors.New(fmt.Errorf("fetch json: %w", err), urlString)
	}

	if list == nil {
		return nil, altshiftErrors.NewWithTrace(nil_error.New("list"))
	}

	return list, nil
}

// ListObjects lists objects in a bucket. Use the query parameter to specify prefix, delimiter,
// maxResults, pageToken, and other query parameters.
func (c *Client) ListObjects(ctx context.Context, bucketName string, query url.Values, options ...fetch_config.Option) (*object_list.ObjectList, error) {
	if bucketName == "" {
		return nil, altshiftErrors.NewWithTrace(empty_error.New("bucket name"))
	}

	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("context err: %w", err)
	}

	u := *c.baseUrl
	u.RawPath = u.Path + "b/" + url.PathEscape(bucketName) + "/o"
	u.Path += "b/" + bucketName + "/o"
	if query != nil {
		u.RawQuery = query.Encode()
	}
	urlString := u.String()

	options = slices.Concat(c.config.FetchOptions, options)
	_, list, err := altshiftHttpUtils.FetchJson[*object_list.ObjectList](ctx, urlString, options...)
	if err != nil {
		return nil, altshiftErrors.New(fmt.Errorf("fetch json: %w", err), urlString)
	}

	if list == nil {
		return nil, altshiftErrors.NewWithTrace(nil_error.New("list"))
	}

	return list, nil
}

// DeleteObject deletes an object from a bucket.
func (c *Client) DeleteObject(ctx context.Context, bucketName string, objectName string, options ...fetch_config.Option) error {
	if bucketName == "" {
		return altshiftErrors.NewWithTrace(empty_error.New("bucket name"))
	}
	if objectName == "" {
		return altshiftErrors.NewWithTrace(empty_error.New("object name"))
	}

	if err := ctx.Err(); err != nil {
		return fmt.Errorf("context err: %w", err)
	}

	u := *c.baseUrl
	u.RawPath = u.Path + "b/" + url.PathEscape(bucketName) + "/o/" + url.PathEscape(objectName)
	u.Path += "b/" + bucketName + "/o/" + objectName
	urlString := u.String()

	options = slices.Concat(c.config.FetchOptions, options, []fetch_config.Option{fetch_config.WithMethod(http.MethodDelete)})
	_, _, err := altshiftHttpUtils.Fetch(ctx, urlString, options...)
	if err != nil {
		return altshiftErrors.New(fmt.Errorf("fetch: %w", err), urlString)
	}

	return nil
}

// DeleteObjectGeneration deletes an object only while generation is its live
// generation. A name written again since its generation was read is left alone,
// and the failure is a Non2xxStatusCodeError with status 412; a name already
// gone fails with 404.
//
// It is the delete for a caller that decided from a listing: between the listing
// and the delete, the name may have been written anew, and what was decided
// about the old object says nothing about the new one.
func (c *Client) DeleteObjectGeneration(
	ctx context.Context,
	bucketName string,
	objectName string,
	generation int64,
	options ...fetch_config.Option,
) error {
	if bucketName == "" {
		return altshiftErrors.NewWithTrace(empty_error.New("bucket name"))
	}
	if objectName == "" {
		return altshiftErrors.NewWithTrace(empty_error.New("object name"))
	}
	if generation <= 0 {
		return altshiftErrors.NewWithTrace(
			fmt.Errorf("%w: generation %d is not positive", altshiftErrors.ErrValidationError, generation),
		)
	}

	if err := ctx.Err(); err != nil {
		return fmt.Errorf("context err: %w", err)
	}

	u := *c.baseUrl
	u.RawPath = u.Path + "b/" + url.PathEscape(bucketName) + "/o/" + url.PathEscape(objectName)
	u.Path += "b/" + bucketName + "/o/" + objectName
	u.RawQuery = url.Values{"ifGenerationMatch": {strconv.FormatInt(generation, 10)}}.Encode()
	urlString := u.String()

	options = slices.Concat(c.config.FetchOptions, options, []fetch_config.Option{fetch_config.WithMethod(http.MethodDelete)})
	if _, _, err := altshiftHttpUtils.Fetch(ctx, urlString, options...); err != nil {
		return altshiftErrors.New(fmt.Errorf("fetch: %w", err), urlString)
	}

	return nil
}

// CopyObject copies an object to another name, in the same bucket or another
// one, and returns the copy's metadata.
//
// The copy happens inside Cloud Storage: the bytes never travel to the caller
// and back, which is what makes it the right way to move an object between
// buckets rather than a download followed by an insert. It is a copy and not a
// move -- the source is left alone, so a caller that wants a move deletes the
// source once the copy has returned, and a failure between the two leaves two
// copies rather than none.
//
// An existing destination is replaced, which is what makes a retry safe: the
// same source copied again writes the same bytes.
func (c *Client) CopyObject(
	ctx context.Context,
	sourceBucketName string,
	sourceObjectName string,
	destinationBucketName string,
	destinationObjectName string,
	options ...fetch_config.Option,
) (*object.Object, error) {
	if sourceBucketName == "" {
		return nil, altshiftErrors.NewWithTrace(empty_error.New("source bucket name"))
	}
	if sourceObjectName == "" {
		return nil, altshiftErrors.NewWithTrace(empty_error.New("source object name"))
	}
	if destinationBucketName == "" {
		return nil, altshiftErrors.NewWithTrace(empty_error.New("destination bucket name"))
	}
	if destinationObjectName == "" {
		return nil, altshiftErrors.NewWithTrace(empty_error.New("destination object name"))
	}

	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("context err: %w", err)
	}

	source := "b/" + sourceBucketName + "/o/" + sourceObjectName
	destination := "b/" + destinationBucketName + "/o/" + destinationObjectName

	u := *c.baseUrl
	u.RawPath = u.Path +
		"b/" + url.PathEscape(sourceBucketName) + "/o/" + url.PathEscape(sourceObjectName) +
		"/copyTo/" +
		"b/" + url.PathEscape(destinationBucketName) + "/o/" + url.PathEscape(destinationObjectName)
	u.Path += source + "/copyTo/" + destination
	urlString := u.String()

	options = slices.Concat(c.config.FetchOptions, options, []fetch_config.Option{fetch_config.WithMethod(http.MethodPost)})

	_, copiedObject, err := altshiftHttpUtils.FetchJson[*object.Object](ctx, urlString, options...)
	if err != nil {
		return nil, altshiftErrors.New(fmt.Errorf("fetch json: %w", err), urlString)
	}
	if copiedObject == nil {
		return nil, altshiftErrors.NewWithTrace(nil_error.New("copied object"))
	}

	return copiedObject, nil
}

// InsertObject uploads an object to a bucket using a multipart upload.
// The metadata should have at least its Name field set. The data parameter contains
// the object content, and contentType specifies its MIME type.
func (c *Client) InsertObject(ctx context.Context, bucketName string, metadata *object.Object, data []byte, contentType string, options ...fetch_config.Option) (*object.Object, error) {
	insertedObject, _, err := c.insertObject(ctx, bucketName, metadata, data, contentType, nil, options...)
	if err != nil {
		return nil, fmt.Errorf("insert object: %w", err)
	}
	// An insert without a precondition either inserts or fails.
	if insertedObject == nil {
		return nil, altshiftErrors.NewWithTrace(nil_error.New("inserted object"))
	}

	return insertedObject, nil
}

// InsertObjectIfAbsent uploads an object only if the name is unused, reporting
// whether it did. It is for objects whose name determines their content — the
// contents of a commit, say — where a replacement is not an update but the same
// thing written again, and where writing it again is not harmless: replacing an
// object deletes the generation readers of it may hold.
func (c *Client) InsertObjectIfAbsent(ctx context.Context, bucketName string, metadata *object.Object, data []byte, contentType string, options ...fetch_config.Option) (*object.Object, bool, error) {
	absent := int64(0)
	insertedObject, inserted, err := c.insertObject(ctx, bucketName, metadata, data, contentType, &absent, options...)
	if err != nil {
		return nil, false, fmt.Errorf("insert object: %w", err)
	}

	return insertedObject, inserted, nil
}

// InsertObjectIfGeneration uploads an object only while generation is the name's live generation, zero meaning the
// name is unused, and reports whether it did. It is the write half of a compare-and-swap: a caller that read an object
// at a generation, and decides what to write from what it read, writes only if no one has written the name since. A
// name written in between is left as it is, and the caller reads it again.
func (c *Client) InsertObjectIfGeneration(
	ctx context.Context,
	bucketName string,
	metadata *object.Object,
	data []byte,
	contentType string,
	generation int64,
	options ...fetch_config.Option,
) (*object.Object, bool, error) {
	if generation < 0 {
		return nil, false, altshiftErrors.NewWithTrace(
			fmt.Errorf("%w: generation %d is negative", altshiftErrors.ErrValidationError, generation),
		)
	}
	insertedObject, inserted, err := c.insertObject(ctx, bucketName, metadata, data, contentType, &generation, options...)
	if err != nil {
		return nil, false, fmt.Errorf("insert object: %w", err)
	}

	return insertedObject, inserted, nil
}

// insertObject uploads the object, and only while ifGeneration is the name's live generation when it is given; a
// precondition that fails is reported as not inserted, without an error.
func (c *Client) insertObject(ctx context.Context, bucketName string, metadata *object.Object, data []byte, contentType string, ifGeneration *int64, options ...fetch_config.Option) (*object.Object, bool, error) {
	if bucketName == "" {
		return nil, false, altshiftErrors.NewWithTrace(empty_error.New("bucket name"))
	}
	if contentType == "" {
		return nil, false, altshiftErrors.NewWithTrace(empty_error.New("content type"))
	}

	if err := ctx.Err(); err != nil {
		return nil, false, fmt.Errorf("context err: %w", err)
	}

	if metadata == nil {
		return nil, false, altshiftErrors.NewWithTrace(nil_error.New("metadata"))
	}

	metadataBytes, err := json.Marshal(metadata)
	if err != nil {
		return nil, false, altshiftErrors.NewWithTrace(fmt.Errorf("json marshal (metadata): %w", err))
	}

	var buf bytes.Buffer
	writer := multipart.NewWriter(&buf)

	metadataHeader := textproto.MIMEHeader{}
	metadataHeader.Set("Content-Type", "application/json; charset=UTF-8")
	metadataPart, err := writer.CreatePart(metadataHeader)
	if err != nil {
		return nil, false, altshiftErrors.NewWithTrace(fmt.Errorf("create part (metadata): %w", err))
	}
	if _, err = metadataPart.Write(metadataBytes); err != nil {
		return nil, false, altshiftErrors.NewWithTrace(fmt.Errorf("write (metadata): %w", err))
	}

	mediaHeader := textproto.MIMEHeader{}
	mediaHeader.Set("Content-Type", contentType)
	mediaPart, err := writer.CreatePart(mediaHeader)
	if err != nil {
		return nil, false, altshiftErrors.NewWithTrace(fmt.Errorf("create part (media): %w", err))
	}
	if _, err = mediaPart.Write(data); err != nil {
		return nil, false, altshiftErrors.NewWithTrace(fmt.Errorf("write (media): %w", err))
	}

	if err = writer.Close(); err != nil {
		return nil, false, altshiftErrors.NewWithTrace(fmt.Errorf("multipart writer close: %w", err))
	}

	u := *c.uploadBaseUrl
	u.RawPath = u.Path + "b/" + url.PathEscape(bucketName) + "/o"
	u.Path += "b/" + bucketName + "/o"
	query := url.Values{"uploadType": {"multipart"}}
	if ifGeneration != nil {
		query.Set("ifGenerationMatch", strconv.FormatInt(*ifGeneration, 10))
	}
	u.RawQuery = query.Encode()
	urlString := u.String()

	options = slices.Concat(
		c.config.FetchOptions,
		options,
		[]fetch_config.Option{
			fetch_config.WithMethod(http.MethodPost),
			fetch_config.WithBody(buf.Bytes()),
			fetch_config.WithHeaders(map[string]string{
				"Content-Type": "multipart/related; boundary=" + writer.Boundary(),
			}),
		},
	)

	_, insertedObject, err := altshiftHttpUtils.FetchJson[*object.Object](ctx, urlString, options...)
	if err != nil {
		// The precondition failing is it doing its work, not a failure: the
		// name was written by someone else, and the caller decides what next.
		if ifGeneration != nil {
			if non2xxError, ok := errors.AsType[*altshiftHttpErrors.Non2xxStatusCodeError](err); ok &&
				non2xxError.StatusCode == http.StatusPreconditionFailed {
				return nil, false, nil
			}
		}

		return nil, false, altshiftErrors.New(fmt.Errorf("fetch json: %w", err), urlString)
	}

	if insertedObject == nil {
		return nil, false, altshiftErrors.NewWithTrace(nil_error.New("insertedObject"))
	}

	return insertedObject, true, nil
}

// MaxSignedUrlExpires is the upper bound on V4 signed URL lifetime enforced by GCS.
const MaxSignedUrlExpires = 7 * 24 * time.Hour

// rfc3986Escape percent-encodes per RFC 3986 unreserved-character rules.
// Used for V4 canonical path segments and query parts: every byte outside
// A-Z / a-z / 0-9 / '-' / '_' / '.' / '~' is encoded as %XX (uppercase hex).
// Multi-byte UTF-8 is handled correctly because each byte is encoded individually.
func rfc3986Escape(s string) string {
	const upperhex = "0123456789ABCDEF"

	var b strings.Builder
	b.Grow(len(s))
	for i := range len(s) {
		c := s[i]
		switch {
		case (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9'):
			b.WriteByte(c)
		case c == '-' || c == '_' || c == '.' || c == '~':
			b.WriteByte(c)
		default:
			b.WriteByte('%')
			b.WriteByte(upperhex[c>>4])
			b.WriteByte(upperhex[c&0x0f])
		}
	}
	return b.String()
}

// rfc3986EscapeObjectPath escapes an object name preserving '/' literals as required
// by the V4 canonical request format.
func rfc3986EscapeObjectPath(name string) string {
	parts := strings.Split(name, "/")
	for i, p := range parts {
		parts[i] = rfc3986Escape(p)
	}
	return strings.Join(parts, "/")
}

// canonicalQueryString builds the canonical query string from sorted (key, value) pairs,
// percent-encoding both keys and values per RFC 3986. Sorting is by encoded key, which
// — for our standard X-Goog-* parameters — matches sorting by raw key.
func canonicalQueryString(values url.Values) string {
	keys := make([]string, 0, len(values))
	for k := range values {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	var parts []string
	for _, k := range keys {
		ek := rfc3986Escape(k)
		for _, v := range values[k] {
			parts = append(parts, ek+"="+rfc3986Escape(v))
		}
	}

	return strings.Join(parts, "&")
}

// SignedUrl returns a V4 signed URL for the given object. The URL grants temporary
// access to perform the given HTTP method against the object, valid for the given
// duration (capped at 7 days by GCS). The signer's identity is embedded in the URL —
// the runtime must be able to sign on behalf of that identity (e.g. an in-process
// RSA key, or via IAM Credentials' signBlob).
//
// Only the host header is signed; payloads are sent as UNSIGNED-PAYLOAD, so the
// resulting URL works with any request body content.
func (c *Client) SignedUrl(
	ctx context.Context,
	s signer.Signer,
	method string,
	bucketName string,
	objectName string,
	expires time.Duration,
) (string, error) {
	if s == nil {
		return "", altshiftErrors.NewWithTrace(nil_error.New("signer"))
	}
	if bucketName == "" {
		return "", altshiftErrors.NewWithTrace(empty_error.New("bucket name"))
	}
	if objectName == "" {
		return "", altshiftErrors.NewWithTrace(empty_error.New("object name"))
	}
	if method == "" {
		method = http.MethodGet
	}

	if err := ctx.Err(); err != nil {
		return "", fmt.Errorf("context err: %w", err)
	}

	expiresSeconds := int64(expires / time.Second)
	if expiresSeconds <= 0 || expires > MaxSignedUrlExpires {
		return "", altshiftErrors.NewWithTrace(
			fmt.Errorf("%w: expires out of range (must be > 0 and <= 7 days): %s", altshiftErrors.ErrValidationError, expires),
		)
	}

	signerEmail := s.Email()
	if signerEmail == "" {
		return "", altshiftErrors.NewWithTrace(empty_error.New("signer email"))
	}

	now := time.Now().UTC()
	datestamp := now.Format("20060102")
	datetime := now.Format("20060102T150405Z")

	credentialScope := datestamp + "/auto/storage/goog4_request"
	credential := signerEmail + "/" + credentialScope

	host := c.baseUrl.Host
	encodedPath := "/" + rfc3986Escape(bucketName) + "/" + rfc3986EscapeObjectPath(objectName)

	const signedHeaders = "host"
	canonicalHeaders := "host:" + host + "\n"

	queryValues := url.Values{}
	queryValues.Set("X-Goog-Algorithm", "GOOG4-RSA-SHA256")
	queryValues.Set("X-Goog-Credential", credential)
	queryValues.Set("X-Goog-Date", datetime)
	queryValues.Set("X-Goog-Expires", strconv.FormatInt(expiresSeconds, 10))
	queryValues.Set("X-Goog-SignedHeaders", signedHeaders)

	canonicalQuery := canonicalQueryString(queryValues)

	canonicalRequest := strings.Join([]string{
		method,
		encodedPath,
		canonicalQuery,
		canonicalHeaders,
		signedHeaders,
		"UNSIGNED-PAYLOAD",
	}, "\n")

	canonicalRequestHash := sha256.Sum256([]byte(canonicalRequest))

	stringToSign := strings.Join([]string{
		"GOOG4-RSA-SHA256",
		datetime,
		credentialScope,
		hex.EncodeToString(canonicalRequestHash[:]),
	}, "\n")

	signature, err := s.Sign(ctx, []byte(stringToSign))
	if err != nil {
		return "", altshiftErrors.New(fmt.Errorf("signer sign: %w", err))
	}

	// The query has to be the canonical one that was signed, RFC 3986 encoded, which url.Values would re-encode as a form.
	return c.baseUrl.Scheme + "://" + host + encodedPath + "?" + canonicalQuery + //nolint:urlconcat // the signed canonical query
		"&X-Goog-Signature=" + hex.EncodeToString(signature), nil
}
