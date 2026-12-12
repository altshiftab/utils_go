// Package policies reads Workspace settings through the Cloud Identity Policy API: 2-step verification,
// passkeys, and the settings of the other applications, as policies on organizational units and groups.
package policies

import (
	"context"
	"net/url"
	"slices"
	"strconv"

	"github.com/altshiftab/utils_go/pkg/cloud/gws/policies/policies_config"
	"github.com/altshiftab/utils_go/pkg/cloud/gws/policies/types/policy"
	"github.com/altshiftab/utils_go/pkg/cloud/internal/rest"
	"github.com/altshiftab/utils_go/pkg/http/types/fetch_config"
)

const Domain = "cloudidentity.googleapis.com"

// pageSize is the most policies the API returns in one page.
const pageSize = 100

var defaultBaseUrl = &url.URL{
	Scheme: "https",
	Host:   Domain,
}

type Client struct {
	baseUrl *url.URL
	config  *policies_config.Config
}

func NewClient(options ...policies_config.Option) *Client {
	config := policies_config.New(options...)
	baseUrl := config.BaseUrl
	if baseUrl == nil {
		baseUrl = defaultBaseUrl
	}
	u := *baseUrl
	u.Path = "/v1/policies"
	return &Client{baseUrl: &u, config: config}
}

func (c *Client) fetchOptions(options []fetch_config.Option) []fetch_config.Option {
	return slices.Concat(c.config.FetchOptions, options)
}

type listPoliciesResponse struct {
	Policies      []*policy.Policy `json:"policies"`
	NextPageToken string           `json:"nextPageToken"`
}

// List returns the policies of the caller's customer that filter selects, or every one of them when it is
// empty. filter is a CEL expression, such as setting.type.matches(".*security\\.two_step_verification.*").
// Pages come back short of pageSize, even empty, with more to follow, so every page is read.
func (c *Client) List(ctx context.Context, filter string, options ...fetch_config.Option) ([]*policy.Policy, error) {
	return rest.ListPaginated(
		ctx,
		func(pageToken string) string {
			query := url.Values{"pageSize": {strconv.Itoa(pageSize)}}
			if filter != "" {
				query.Set("filter", filter)
			}
			if pageToken != "" {
				query.Set("pageToken", pageToken)
			}
			return rest.Url(c.baseUrl, query)
		},
		func(response *listPoliciesResponse) ([]*policy.Policy, string) {
			return response.Policies, response.NextPageToken
		},
		c.fetchOptions(options),
	)
}
