// Package rest provides shared request helpers for the cloud API wrapper
// packages: context checking, JSON fetching, response nil-checking, and
// nextPageToken pagination.
//
// What these APIs carry is private -- mail, files, events, secrets, prompts, and what was searched for -- so every
// request here is fetched with fetch_config.WithPrivate, and an error names the URL without its query.
package rest

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"slices"

	altshiftErrors "github.com/altshiftab/utils_go/pkg/errors"
	"github.com/altshiftab/utils_go/pkg/errors/types/nil_error"
	"github.com/altshiftab/utils_go/pkg/http/types/fetch_config"
	altshiftHttpUtils "github.com/altshiftab/utils_go/pkg/http/utils"
)

// ErrNoLocation is an answer that names no address, or none that can be read, where one was to be.
var ErrNoLocation = errors.New("no location in the response")

// private is the caller's options after fetch_config.WithPrivate, so that a caller could still say otherwise.
func private(options []fetch_config.Option) []fetch_config.Option {
	return append([]fetch_config.Option{fetch_config.WithPrivate(true)}, options...)
}

// GetJson performs a GET request and returns the decoded, nil-checked response.
func GetJson[T any](ctx context.Context, urlString string, options []fetch_config.Option) (*T, error) {
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("context err: %w", err)
	}

	_, value, err := altshiftHttpUtils.FetchJson[*T](ctx, urlString, private(options)...)
	if err != nil {
		return nil, altshiftErrors.New(fmt.Errorf("fetch json: %w", err), withoutQuery(urlString))
	}

	if value == nil {
		return nil, altshiftErrors.NewWithTrace(nil_error.New("response value"))
	}

	return value, nil
}

// GetBytes performs a GET request and returns the response body as it is, with
// the content type it was served as: a file's content rather than a resource's
// description.
func GetBytes(ctx context.Context, urlString string, options []fetch_config.Option) ([]byte, string, error) {
	if err := ctx.Err(); err != nil {
		return nil, "", fmt.Errorf("context err: %w", err)
	}

	response, body, err := altshiftHttpUtils.Fetch(ctx, urlString, private(options)...)
	if err != nil {
		return nil, "", altshiftErrors.New(fmt.Errorf("fetch: %w", err), withoutQuery(urlString))
	}
	if response == nil {
		return nil, "", altshiftErrors.NewWithTrace(nil_error.New("response"))
	}

	return body, response.Header.Get("Content-Type"), nil
}

// SendJson performs a request with the given method and JSON body and returns
// the decoded, nil-checked response.
func SendJson[T any, B any](
	ctx context.Context,
	method string,
	urlString string,
	body B,
	options []fetch_config.Option,
) (*T, error) {
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("context err: %w", err)
	}

	options = append(slices.Clip(options), fetch_config.WithMethod(method))
	_, value, err := altshiftHttpUtils.FetchJsonWithBody[*T](ctx, urlString, body, private(options)...)
	if err != nil {
		return nil, altshiftErrors.New(fmt.Errorf("fetch json with body: %w", err), withoutQuery(urlString))
	}

	if value == nil {
		return nil, altshiftErrors.NewWithTrace(nil_error.New("response value"))
	}

	return value, nil
}

// SendJsonForLocation performs a request with the given method and JSON body
// and returns the address its answer names in the Location header: where an
// upload it opened is sent. A body the answer has is JSON, and is ignored.
func SendJsonForLocation[B any](
	ctx context.Context,
	method string,
	urlString string,
	body B,
	options []fetch_config.Option,
) (*url.URL, error) {
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("context err: %w", err)
	}

	options = append(slices.Clip(options), fetch_config.WithMethod(method))
	response, _, err := altshiftHttpUtils.FetchJsonWithBody[*struct{}](ctx, urlString, body, private(options)...)
	if err != nil {
		return nil, altshiftErrors.New(fmt.Errorf("fetch json with body: %w", err), withoutQuery(urlString))
	}
	if response == nil {
		return nil, altshiftErrors.NewWithTrace(nil_error.New("response"))
	}

	// The error of an address that does not parse would name it, and it may carry a credential.
	location, err := response.Location()
	if err != nil || location == nil {
		return nil, altshiftErrors.NewWithTrace(ErrNoLocation, withoutQuery(urlString))
	}

	return location, nil
}

// SendBytes performs a request with the given method and a raw body of the
// given content type, and returns the decoded, nil-checked JSON response.
func SendBytes[T any](
	ctx context.Context,
	method string,
	urlString string,
	body []byte,
	contentType string,
	options []fetch_config.Option,
) (*T, error) {
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("context err: %w", err)
	}

	options = append(
		slices.Clip(options),
		fetch_config.WithMethod(method),
		fetch_config.WithBody(body),
		fetch_config.WithHeaders(map[string]string{"Content-Type": contentType}),
	)
	_, value, err := altshiftHttpUtils.FetchJson[*T](ctx, urlString, private(options)...)
	if err != nil {
		return nil, altshiftErrors.New(fmt.Errorf("fetch json: %w", err), withoutQuery(urlString))
	}

	if value == nil {
		return nil, altshiftErrors.NewWithTrace(nil_error.New("response value"))
	}

	return value, nil
}

// Do performs a request with the given method, ignoring the response body.
func Do(ctx context.Context, method string, urlString string, options []fetch_config.Option) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("context err: %w", err)
	}

	options = append(slices.Clip(options), fetch_config.WithMethod(method))
	if _, _, err := altshiftHttpUtils.Fetch(ctx, urlString, private(options)...); err != nil {
		return altshiftErrors.New(fmt.Errorf("fetch: %w", err), withoutQuery(urlString))
	}

	return nil
}

// DoWithBody performs a request with the given method and JSON body, ignoring
// the response body.
func DoWithBody[B any](
	ctx context.Context,
	method string,
	urlString string,
	body B,
	options []fetch_config.Option,
) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("context err: %w", err)
	}

	options = append(slices.Clip(options), fetch_config.WithMethod(method))
	if _, _, err := altshiftHttpUtils.FetchJsonWithBody[*struct{}](ctx, urlString, body, private(options)...); err != nil {
		return altshiftErrors.New(fmt.Errorf("fetch json with body: %w", err), withoutQuery(urlString))
	}

	return nil
}

// ListPaginated repeatedly performs GET requests, following the page token
// returned by extract until it is empty, and concatenates the extracted items.
func ListPaginated[R any, T any](
	ctx context.Context,
	makeUrlString func(pageToken string) string,
	extract func(response *R) (items []T, nextPageToken string),
	options []fetch_config.Option,
) ([]T, error) {
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("context err: %w", err)
	}

	var all []T
	pageToken := ""

	for {
		urlString := makeUrlString(pageToken)

		_, response, err := altshiftHttpUtils.FetchJson[*R](ctx, urlString, private(options)...)
		if err != nil {
			return nil, altshiftErrors.New(fmt.Errorf("fetch json: %w", err), withoutQuery(urlString))
		}
		if response == nil {
			break
		}

		items, nextPageToken := extract(response)
		all = append(all, items...)

		if nextPageToken == "" {
			break
		}
		pageToken = nextPageToken
	}

	return all, nil
}
