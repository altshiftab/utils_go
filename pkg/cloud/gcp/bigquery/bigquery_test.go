package bigquery_test

import (
	"context"
	"encoding/json/v2"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"testing"

	"github.com/altshiftab/utils_go/pkg/cloud/gcp/bigquery"
	"github.com/altshiftab/utils_go/pkg/cloud/gcp/bigquery/bigquery_config"
	"github.com/altshiftab/utils_go/pkg/cloud/gcp/bigquery/types/query_parameter"
	"github.com/altshiftab/utils_go/pkg/cloud/gcp/bigquery/types/query_request"
	"github.com/altshiftab/utils_go/pkg/cloud/gcp/bigquery/types/table_row"
	"github.com/altshiftab/utils_go/pkg/cloud/gcp/bigquery/types/table_schema"
	altshiftHttpErrors "github.com/altshiftab/utils_go/pkg/http/errors"
	"github.com/altshiftab/utils_go/pkg/http/types/fetch_config"
)

func newClient(t *testing.T, handler http.HandlerFunc) *bigquery.Client {
	t.Helper()

	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)

	baseUrl, err := url.Parse(server.URL)
	if err != nil {
		t.Fatalf("parse server url: %v", err)
	}

	return bigquery.NewClient(
		bigquery_config.WithBaseUrl(baseUrl),
		bigquery_config.WithFetchOptions(fetch_config.WithHttpClient(server.Client())),
	)
}

func TestQuery(t *testing.T) {
	t.Parallel()

	var gotMethod, gotPath string
	var gotBody map[string]any
	client := newClient(t, func(w http.ResponseWriter, r *http.Request) {
		gotMethod, gotPath = r.Method, r.URL.Path

		body, _ := io.ReadAll(r.Body)
		if err := json.Unmarshal(body, &gotBody); err != nil {
			t.Errorf("unmarshal request: %v", err)
		}

		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"jobComplete":true,"totalBytesProcessed":"129900000000","totalRows":"0"}`))
	})

	request := query_request.NewStandardSql(
		"SELECT 1 WHERE @pattern != ''",
		query_parameter.NewString("pattern", "x"),
	)
	request.DryRun = true
	request.MaximumBytesBilled = 150_000_000_000

	response, err := client.Query(context.Background(), "test-proj", request)
	if err != nil {
		t.Fatalf("query: %v", err)
	}

	if gotMethod != http.MethodPost {
		t.Errorf("method = %q, want POST", gotMethod)
	}
	if want := "/bigquery/v2/projects/test-proj/queries"; gotPath != want {
		t.Errorf("path = %q, want %q", gotPath, want)
	}
	// Left out, the field has the API read the query as legacy SQL.
	if useLegacySql, ok := gotBody["useLegacySql"].(bool); !ok || useLegacySql {
		t.Errorf("useLegacySql = %v, want false", gotBody["useLegacySql"])
	}
	if gotBody["dryRun"] != true {
		t.Errorf("dryRun = %v, want true", gotBody["dryRun"])
	}
	// An int64 goes over the wire as a string.
	if gotBody["maximumBytesBilled"] != "150000000000" {
		t.Errorf("maximumBytesBilled = %#v, want the string 150000000000", gotBody["maximumBytesBilled"])
	}
	if gotBody["parameterMode"] != "NAMED" {
		t.Errorf("parameterMode = %v, want NAMED", gotBody["parameterMode"])
	}
	wantParameters := []any{map[string]any{
		"name":           "pattern",
		"parameterType":  map[string]any{"type": "STRING"},
		"parameterValue": map[string]any{"value": "x"},
	}}
	gotParameters, _ := json.Marshal(gotBody["queryParameters"], json.Deterministic(true))
	wantParametersJson, _ := json.Marshal(wantParameters, json.Deterministic(true))
	if string(gotParameters) != string(wantParametersJson) {
		t.Errorf("queryParameters = %s, want %s", gotParameters, wantParametersJson)
	}

	if response.TotalBytesProcessed != 129_900_000_000 {
		t.Errorf("TotalBytesProcessed = %d, want 129900000000", response.TotalBytesProcessed)
	}
	if !response.JobComplete {
		t.Error("JobComplete = false, want true")
	}
}

func TestQueryArguments(t *testing.T) {
	t.Parallel()

	client := newClient(t, func(http.ResponseWriter, *http.Request) {
		t.Error("a request was made")
	})

	testCases := []struct {
		name    string
		project string
		request *query_request.Request
	}{
		{name: "no project", request: query_request.NewStandardSql("SELECT 1")},
		{name: "no request", project: "test-proj"},
	}
	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			if _, err := client.Query(context.Background(), testCase.project, testCase.request); err == nil {
				t.Error("no error")
			}
		})
	}

	if _, err := client.GetQueryResults(context.Background(), "", "job", nil); err == nil {
		t.Error("get query results with no project: no error")
	}
	if _, err := client.GetQueryResults(context.Background(), "test-proj", "", nil); err == nil {
		t.Error("get query results with no job id: no error")
	}
}

// cellStrings is the scalar values of the rows' cells.
func cellStrings(rows []*table_row.Row) [][]string {
	var values [][]string
	for _, row := range rows {
		var rowValues []string
		for _, cell := range row.F {
			value, _ := cell.String()
			rowValues = append(rowValues, value)
		}
		values = append(values, rowValues)
	}

	return values
}

func TestQueryFunc(t *testing.T) {
	t.Parallel()

	const schema = `"schema":{"fields":[{"name":"repo","type":"STRING"},{"name":"commits","type":"INTEGER"}]}`
	const jobReference = `"jobReference":{"projectId":"test-proj","jobId":"job-1","location":"US"}`

	testCases := []struct {
		name string
		// responses are served in order: the first to jobs.query, the rest to jobs.getQueryResults.
		responses []string
		// wantQueries are the queries of the requests to jobs.getQueryResults.
		wantQueries []string
		wantPages   [][][]string
		wantBytes   int64
		// wantProcessed is what the query scanned, which a query that was waited for says too.
		wantProcessed int64
	}{
		{
			name: "complete in one page",
			responses: []string{
				`{"jobComplete":true,` + jobReference + `,` + schema + `,"totalBytesBilled":"7","rows":[{"f":[{"v":"a/b"},{"v":"3"}]}]}`,
			},
			wantPages: [][][]string{{{"a/b", "3"}}},
			wantBytes: 7,
		},
		{
			name: "no rows",
			responses: []string{
				`{"jobComplete":true,` + jobReference + `,` + schema + `,"totalBytesBilled":"7"}`,
			},
			wantBytes: 7,
		},
		{
			name: "waited for, then paged",
			responses: []string{
				`{"jobComplete":false,` + jobReference + `}`,
				`{"jobComplete":false,` + jobReference + `}`,
				`{"jobComplete":true,` + jobReference + `,` + schema + `,"totalBytesProcessed":"9","pageToken":"p2","rows":[{"f":[{"v":"a/b"},{"v":"3"}]}]}`,
				`{"jobComplete":true,` + jobReference + `,` + schema + `,"pageToken":"p3","rows":[{"f":[{"v":"c/d"},{"v":null}]}]}`,
				`{"jobComplete":true,` + jobReference + `,` + schema + `,"rows":[{"f":[{"v":"e/f"},{"v":"1"}]}]}`,
			},
			wantQueries: []string{
				"location=US&maxResults=1&timeoutMs=5000",
				"location=US&maxResults=1&timeoutMs=5000",
				"location=US&maxResults=1&pageToken=p2",
				"location=US&maxResults=1&pageToken=p3",
			},
			wantPages:     [][][]string{{{"a/b", "3"}}, {{"c/d", ""}}, {{"e/f", "1"}}},
			wantProcessed: 9,
		},
	}
	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			var requests int
			var gotQueries []string
			client := newClient(t, func(w http.ResponseWriter, r *http.Request) {
				if requests >= len(testCase.responses) {
					t.Errorf("unexpected request %d: %s %s", requests, r.Method, r.URL)
					w.WriteHeader(http.StatusInternalServerError)
					return
				}

				if requests == 0 {
					if r.Method != http.MethodPost || r.URL.Path != "/bigquery/v2/projects/test-proj/queries" {
						t.Errorf("first request = %s %s, want the query", r.Method, r.URL.Path)
					}
				} else {
					if r.Method != http.MethodGet || r.URL.Path != "/bigquery/v2/projects/test-proj/queries/job-1" {
						t.Errorf("request %d = %s %s, want the job's results", requests, r.Method, r.URL.Path)
					}
					gotQueries = append(gotQueries, r.URL.Query().Encode())
				}

				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(testCase.responses[requests]))
				requests++
			})

			request := query_request.NewStandardSql("SELECT repo, commits FROM t")
			request.MaxResults = 1
			request.TimeoutMs = 5000

			var gotPages [][][]string
			response, err := client.QueryFunc(
				context.Background(),
				"test-proj",
				request,
				func(schema *table_schema.Schema, rows []*table_row.Row) error {
					if schema == nil || len(schema.Fields) != 2 || schema.Fields[0].Name != "repo" {
						t.Errorf("schema = %+v, want the result's two fields", schema)
					}
					gotPages = append(gotPages, cellStrings(rows))

					return nil
				},
			)
			if err != nil {
				t.Fatalf("query func: %v", err)
			}

			if requests != len(testCase.responses) {
				t.Errorf("requests = %d, want %d", requests, len(testCase.responses))
			}
			if !slices.Equal(gotQueries, testCase.wantQueries) {
				t.Errorf("result queries = %q, want %q", gotQueries, testCase.wantQueries)
			}
			if !slices.EqualFunc(gotPages, testCase.wantPages, func(a, b [][]string) bool {
				return slices.EqualFunc(a, b, slices.Equal[[]string])
			}) {
				t.Errorf("pages = %q, want %q", gotPages, testCase.wantPages)
			}
			if response.TotalBytesProcessed != testCase.wantProcessed {
				t.Errorf("TotalBytesProcessed = %d, want %d", response.TotalBytesProcessed, testCase.wantProcessed)
			}
			if response.TotalBytesBilled != testCase.wantBytes {
				t.Errorf("TotalBytesBilled = %d, want %d", response.TotalBytesBilled, testCase.wantBytes)
			}
		})
	}
}

func TestQueryFuncDryRun(t *testing.T) {
	t.Parallel()

	var requests int
	client := newClient(t, func(w http.ResponseWriter, _ *http.Request) {
		requests++
		w.Header().Set("Content-Type", "application/json")
		// A dry run names no job and is not asked for again, complete or not.
		_, _ = w.Write([]byte(`{"jobComplete":false,"totalBytesProcessed":"42"}`))
	})

	request := query_request.NewStandardSql("SELECT 1")
	request.DryRun = true

	response, err := client.QueryFunc(
		context.Background(),
		"test-proj",
		request,
		func(*table_schema.Schema, []*table_row.Row) error {
			t.Error("rows of a dry run")
			return nil
		},
	)
	if err != nil {
		t.Fatalf("query func: %v", err)
	}
	if requests != 1 {
		t.Errorf("requests = %d, want 1", requests)
	}
	if response.TotalBytesProcessed != 42 {
		t.Errorf("TotalBytesProcessed = %d, want 42", response.TotalBytesProcessed)
	}
}

var errStop = errors.New("stop")

// noRows takes the rows handed to it and does nothing with them.
func noRows(*table_schema.Schema, []*table_row.Row) error { return nil }

// TestQueryFuncNoOnRows checks that later pages are not fetched when there is nothing to hand them to.
func TestQueryFuncNoOnRows(t *testing.T) {
	t.Parallel()

	var requests int
	client := newClient(t, func(w http.ResponseWriter, _ *http.Request) {
		requests++
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(
			`{"jobComplete":true,"jobReference":{"jobId":"job-1"},"totalRows":"2","pageToken":"p2","rows":[{"f":[{"v":"a"}]}]}`,
		))
	})

	response, err := client.QueryFunc(context.Background(), "test-proj", query_request.NewStandardSql("SELECT 1"), nil)
	if err != nil {
		t.Fatalf("query func: %v", err)
	}
	if requests != 1 {
		t.Errorf("requests = %d, want 1", requests)
	}
	if response.TotalRows != 2 || len(response.Rows) != 1 {
		t.Errorf("response = %d rows of %d, want the first page of 2", len(response.Rows), response.TotalRows)
	}
}

func TestQueryFuncErrors(t *testing.T) {
	t.Parallel()

	const jobReference = `"jobReference":{"projectId":"test-proj","jobId":"job-1","location":"US"}`
	const row = `"rows":[{"f":[{"v":"a"}]}]`

	testCases := []struct {
		name      string
		responses []string
		// status is what the request after the responses is answered with.
		status  int
		onRows  func(*table_schema.Schema, []*table_row.Row) error
		wantErr error
	}{
		{
			name:    "query refused",
			status:  http.StatusBadRequest,
			wantErr: altshiftHttpErrors.ErrNon2xxStatusCode,
		},
		{
			name:      "waiting refused",
			responses: []string{`{"jobComplete":false,` + jobReference + `}`},
			status:    http.StatusBadRequest,
			wantErr:   altshiftHttpErrors.ErrNon2xxStatusCode,
		},
		{
			name:      "page refused",
			responses: []string{`{"jobComplete":true,` + jobReference + `,"pageToken":"p2",` + row + `}`},
			onRows:    noRows,
			status:    http.StatusBadRequest,
			wantErr:   altshiftHttpErrors.ErrNon2xxStatusCode,
		},
		{
			name: "page incomplete",
			responses: []string{
				`{"jobComplete":true,` + jobReference + `,"pageToken":"p2",` + row + `}`,
				`{"jobComplete":false,` + jobReference + `}`,
			},
			onRows:  noRows,
			wantErr: bigquery.ErrResultPageIncomplete,
		},
		{
			name:      "incomplete with no job named",
			responses: []string{`{"jobComplete":false}`},
		},
		{
			name:      "more pages with no job named",
			responses: []string{`{"jobComplete":true,"pageToken":"p2",` + row + `}`},
			onRows:    noRows,
		},
		{
			name:      "on rows fails",
			responses: []string{`{"jobComplete":true,` + jobReference + `,"pageToken":"p2",` + row + `}`},
			onRows:    func(*table_schema.Schema, []*table_row.Row) error { return errStop },
			wantErr:   errStop,
		},
	}
	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			var requests int
			client := newClient(t, func(w http.ResponseWriter, _ *http.Request) {
				defer func() { requests++ }()

				w.Header().Set("Content-Type", "application/json")
				if requests >= len(testCase.responses) {
					status := testCase.status
					if status == 0 {
						t.Errorf("unexpected request %d", requests)
						status = http.StatusInternalServerError
					}
					w.WriteHeader(status)
					_, _ = w.Write([]byte(`{"error":{"message":"refused"}}`))
					return
				}
				_, _ = w.Write([]byte(testCase.responses[requests]))
			})

			_, err := client.QueryFunc(
				context.Background(),
				"test-proj",
				query_request.NewStandardSql("SELECT 1"),
				testCase.onRows,
			)
			if err == nil {
				t.Fatal("no error")
			}
			if testCase.wantErr != nil && !errors.Is(err, testCase.wantErr) {
				t.Errorf("error = %v, want %v", err, testCase.wantErr)
			}
		})
	}
}

func TestListJobs(t *testing.T) {
	t.Parallel()

	pages := map[string]string{
		"": `{"jobs":[{"id":"a","statistics":{"query":{"totalBytesBilled":"10"}}},{"id":"b"}],"nextPageToken":"p2"}`,
		"p2": `{"jobs":[{"id":"c","configuration":{"jobType":"QUERY","dryRun":true},` +
			`"statistics":{"creationTime":"1798200000000","query":{"totalBytesBilled":"5","cacheHit":true}}}]}`,
	}

	var gotQueries []string
	client := newClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/bigquery/v2/projects/test-proj/jobs" {
			t.Errorf("request = %s %s, want the project's jobs", r.Method, r.URL.Path)
		}
		gotQueries = append(gotQueries, r.URL.Query().Encode())

		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(pages[r.URL.Query().Get("pageToken")]))
	})

	query := url.Values{"allUsers": {"true"}, "minCreationTime": {"1798000000000"}}
	jobs, err := client.ListJobs(context.Background(), "test-proj", query)
	if err != nil {
		t.Fatalf("list jobs: %v", err)
	}

	wantQueries := []string{
		"allUsers=true&minCreationTime=1798000000000",
		"allUsers=true&minCreationTime=1798000000000&pageToken=p2",
	}
	if !slices.Equal(gotQueries, wantQueries) {
		t.Errorf("queries = %q, want %q", gotQueries, wantQueries)
	}
	// The caller's query is its own, with no page token left in it.
	if query.Has("pageToken") {
		t.Error("the caller's query was given a page token")
	}

	var ids []string
	var billed int64
	for _, job := range jobs {
		ids = append(ids, job.Id)
		billed += job.BytesBilled()
	}
	if !slices.Equal(ids, []string{"a", "b", "c"}) {
		t.Errorf("jobs = %q, want a, b and c", ids)
	}
	if billed != 15 {
		t.Errorf("bytes billed = %d, want 15", billed)
	}
	if len(jobs) != 3 {
		t.Fatalf("jobs = %d, want 3", len(jobs))
	}
	last := jobs[2]
	if last.Configuration == nil || !last.Configuration.DryRun {
		t.Errorf("the last job's configuration = %+v, want a dry run", last.Configuration)
	}
	if last.Statistics == nil || last.Statistics.CreationTime != 1_798_200_000_000 {
		t.Errorf("the last job's statistics = %+v, want its creation time", last.Statistics)
	}

	if _, err := client.ListJobs(context.Background(), "", nil); err == nil {
		t.Error("list jobs with no project: no error")
	}

	refusing := newClient(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusForbidden)
	})
	if _, err := refusing.ListJobs(context.Background(), "test-proj", nil); !errors.Is(err, altshiftHttpErrors.ErrNon2xxStatusCode) {
		t.Errorf("list jobs refused: error = %v, want a status code error", err)
	}
}
