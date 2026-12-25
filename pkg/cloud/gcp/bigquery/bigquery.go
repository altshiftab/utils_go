// Package bigquery is a client for the part of the BigQuery REST API that runs a query and reads its result.
package bigquery

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"

	"github.com/altshiftab/utils_go/pkg/cloud/gcp/bigquery/bigquery_config"
	"github.com/altshiftab/utils_go/pkg/cloud/gcp/bigquery/types/job"
	"github.com/altshiftab/utils_go/pkg/cloud/gcp/bigquery/types/job_list"
	"github.com/altshiftab/utils_go/pkg/cloud/gcp/bigquery/types/query_request"
	"github.com/altshiftab/utils_go/pkg/cloud/gcp/bigquery/types/query_response"
	"github.com/altshiftab/utils_go/pkg/cloud/gcp/bigquery/types/table_row"
	"github.com/altshiftab/utils_go/pkg/cloud/gcp/bigquery/types/table_schema"
	"github.com/altshiftab/utils_go/pkg/cloud/internal/rest"
	altshiftErrors "github.com/altshiftab/utils_go/pkg/errors"
	"github.com/altshiftab/utils_go/pkg/errors/types/empty_error"
	"github.com/altshiftab/utils_go/pkg/errors/types/nil_error"
	"github.com/altshiftab/utils_go/pkg/http/types/fetch_config"
)

const (
	Domain = "bigquery.googleapis.com"

	// Scope is the OAuth scope that running a query and reading its result take.
	Scope = "https://www.googleapis.com/auth/bigquery"
)

// ErrResultPageIncomplete is a page of a completed query's result that says the query is not complete.
var ErrResultPageIncomplete = errors.New("result page incomplete")

var defaultBaseUrl = &url.URL{
	Scheme: "https",
	Host:   Domain,
}

type Client struct {
	baseUrl *url.URL
	config  *bigquery_config.Config
}

func NewClient(options ...bigquery_config.Option) *Client {
	config := bigquery_config.New(options...)
	baseUrl := config.BaseUrl
	if baseUrl == nil {
		baseUrl = defaultBaseUrl
	}
	u := *baseUrl
	u.Path = "/bigquery/v2/"

	return &Client{baseUrl: &u, config: config}
}

// Query starts a query, billed to the project, and waits for it as long as the request's TimeoutMs says, ten seconds
// when it says nothing. A response that is not JobComplete has no result yet: GetQueryResults asks for it again.
// The runtime identity needs bigquery.jobs.create on the project, and read access to the tables the query names.
//
// A query costs what it scans, whatever it returns. Set the request's DryRun to learn that first, and its
// MaximumBytesBilled to have the query refused rather than cost more.
func (c *Client) Query(
	ctx context.Context,
	project string,
	request *query_request.Request,
	options ...fetch_config.Option,
) (*query_response.Response, error) {
	if project == "" {
		return nil, altshiftErrors.NewWithTrace(empty_error.New("project"))
	}
	if request == nil {
		return nil, altshiftErrors.NewWithTrace(nil_error.New("query request"))
	}

	return rest.SendJson[query_response.Response](
		ctx,
		http.MethodPost,
		rest.Url(c.baseUrl, nil, "projects", project, "queries"),
		request,
		slices.Concat(c.config.FetchOptions, options),
	)
}

// GetQueryResults asks for the result of a query started earlier: for the query to complete, or for a later page of
// its rows. The query parameters are those of jobs.getQueryResults: location, which has to be the job's, pageToken,
// maxResults and timeoutMs.
func (c *Client) GetQueryResults(
	ctx context.Context,
	project string,
	jobId string,
	query url.Values,
	options ...fetch_config.Option,
) (*query_response.Response, error) {
	if project == "" {
		return nil, altshiftErrors.NewWithTrace(empty_error.New("project"))
	}
	if jobId == "" {
		return nil, altshiftErrors.NewWithTrace(empty_error.New("job id"))
	}

	return rest.GetJson[query_response.Response](
		ctx,
		rest.Url(c.baseUrl, query, "projects", project, "queries", jobId),
		slices.Concat(c.config.FetchOptions, options),
	)
}

// ListJobs lists the jobs of a project, the queries run in it among them, newest first, each with what it scanned
// and was billed. Listing runs no query and costs nothing. The query parameters are those of jobs.list: allUsers,
// for the jobs of everyone rather than the caller's own, which takes bigquery.jobs.listAll; minCreationTime and
// maxCreationTime, in milliseconds since the epoch; stateFilter; projection, which has to be full for a job's
// configuration to be there; and maxResults, the size of a page. Every page is fetched.
func (c *Client) ListJobs(
	ctx context.Context,
	project string,
	query url.Values,
	options ...fetch_config.Option,
) ([]*job.Job, error) {
	if project == "" {
		return nil, altshiftErrors.NewWithTrace(empty_error.New("project"))
	}

	return rest.ListPaginated(
		ctx,
		func(pageToken string) string {
			pageQuery := url.Values{}
			for name, values := range query {
				pageQuery[name] = slices.Clone(values)
			}
			if pageToken != "" {
				pageQuery.Set("pageToken", pageToken)
			}

			return rest.Url(c.baseUrl, pageQuery, "projects", project, "jobs")
		},
		func(list *job_list.List) ([]*job.Job, string) {
			return list.Jobs, list.NextPageToken
		},
		slices.Concat(c.config.FetchOptions, options),
	)
}

// QueryFunc runs a query to its end: it waits for the query to complete, however long that takes, and hands the
// result to onRows a page at a time, with the schema the rows' cells follow. It returns the response that completed
// the query, which holds what was scanned and how many rows there are, and the first page of them. What was billed,
// TotalBytesBilled, is in it only where the query completed within the first wait: the API leaves it out of the
// answers to the waiting. TotalBytesProcessed, which the bill is rounded up from, is always there.
//
// A dry run completes at once and has no rows, so onRows is not called for one. With no onRows, nothing is read
// beyond the first page, which there is no one to hand the rest to. An error from onRows ends the
// reading and is returned. Cancelling the context ends the waiting, not the query: BigQuery runs it to its end and
// bills it all the same.
func (c *Client) QueryFunc(
	ctx context.Context,
	project string,
	request *query_request.Request,
	onRows func(schema *table_schema.Schema, rows []*table_row.Row) error,
	options ...fetch_config.Option,
) (*query_response.Response, error) {
	response, err := c.Query(ctx, project, request, options...)
	if err != nil {
		return nil, altshiftErrors.New(fmt.Errorf("query: %w", err))
	}
	if request.DryRun {
		return response, nil
	}

	// The location goes with every request for the result, since the job is looked for only there.
	resultsQuery := func(location string) url.Values {
		query := url.Values{}
		if location != "" {
			query.Set("location", location)
		}
		if request.MaxResults > 0 {
			query.Set("maxResults", strconv.Itoa(request.MaxResults))
		}

		return query
	}

	jobReference := response.JobReference
	for !response.JobComplete {
		// Only a job that is named can be asked for again.
		if jobReference == nil || jobReference.JobId == "" {
			return nil, altshiftErrors.NewWithTrace(nil_error.New("job reference"))
		}

		query := resultsQuery(jobReference.Location)
		if request.TimeoutMs > 0 {
			query.Set("timeoutMs", strconv.Itoa(request.TimeoutMs))
		}

		// The server holds the request until the query completes or its wait runs out, so this does not spin.
		response, err = c.GetQueryResults(ctx, project, jobReference.JobId, query, options...)
		if err != nil {
			return nil, altshiftErrors.New(fmt.Errorf("get query results: %w", err), jobReference)
		}
	}

	completed := response
	if onRows == nil {
		return completed, nil
	}

	for {
		if len(response.Rows) != 0 {
			if err := onRows(completed.Schema, response.Rows); err != nil {
				return nil, fmt.Errorf("on rows: %w", err)
			}
		}

		if response.PageToken == "" {
			return completed, nil
		}
		if jobReference == nil || jobReference.JobId == "" {
			return nil, altshiftErrors.NewWithTrace(nil_error.New("job reference"))
		}

		query := resultsQuery(jobReference.Location)
		query.Set("pageToken", response.PageToken)

		response, err = c.GetQueryResults(ctx, project, jobReference.JobId, query, options...)
		if err != nil {
			return nil, altshiftErrors.New(fmt.Errorf("get query results: %w", err), jobReference)
		}
		// A later page that is not complete has no rows to read on from, and no token either.
		if !response.JobComplete {
			return nil, altshiftErrors.NewWithTrace(
				ErrResultPageIncomplete,
				jobReference,
			)
		}
	}
}
