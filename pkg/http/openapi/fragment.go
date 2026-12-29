package openapi

import (
	"fmt"
	"maps"
	"net/http"
	"slices"

	altshiftErrors "github.com/altshiftab/utils_go/pkg/errors"
	"github.com/altshiftab/utils_go/pkg/errors/types/nil_error"
	openapiErrors "github.com/altshiftab/utils_go/pkg/http/openapi/errors"
	openapiTypes "github.com/altshiftab/utils_go/pkg/http/openapi/types"
)

// methodOperation is an operation of a path item with the method it is served under.
type methodOperation struct {
	method    string
	operation *openapiTypes.Operation
}

// operationsOf are the path item's operations, in a settled order.
func operationsOf(pathItem *openapiTypes.PathItem) []*methodOperation {
	if pathItem == nil {
		return nil
	}

	all := []*methodOperation{
		{method: http.MethodGet, operation: pathItem.Get},
		{method: http.MethodPut, operation: pathItem.Put},
		{method: http.MethodPost, operation: pathItem.Post},
		{method: http.MethodDelete, operation: pathItem.Delete},
		{method: http.MethodOptions, operation: pathItem.Options},
		{method: http.MethodHead, operation: pathItem.Head},
		{method: http.MethodPatch, operation: pathItem.Patch},
		{method: http.MethodTrace, operation: pathItem.Trace},
		{method: MethodQuery, operation: pathItem.Query},
	}

	return slices.DeleteFunc(all, func(candidate *methodOperation) bool { return candidate.operation == nil })
}

func conflict(kind string, name string) error {
	return altshiftErrors.NewWithTrace(fmt.Errorf("%w: %s %s", openapiErrors.ErrFragmentConflict, kind, name), name)
}

// mergeFragment adds the fragment to the document, refusing one that claims what the document
// already holds. The operation ids the document uses are kept in operationIds, by the operation that
// claimed each.
//
// The document's maps are its own, so nothing of the fragment is changed by the merge: a fragment is
// commonly a value its package hands to every caller.
func mergeFragment(document *openapiTypes.Document, fragment *openapiTypes.Fragment, operationIds map[string]string) error {
	if fragment == nil {
		return altshiftErrors.NewWithTrace(nil_error.New("fragment"))
	}

	for _, path := range slices.Sorted(maps.Keys(fragment.Paths)) {
		pathItem, ok := document.Paths[path]
		if !ok {
			pathItem = &openapiTypes.PathItem{}
			document.Paths[path] = pathItem
		}

		held := operationsOf(pathItem)
		for _, added := range operationsOf(fragment.Paths[path]) {
			name := added.method + " " + path

			if slices.ContainsFunc(held, func(other *methodOperation) bool { return other.method == added.method }) {
				return conflict("operation", name)
			}

			operationId := added.operation.OperationId
			if existing, ok := operationIds[operationId]; ok {
				return altshiftErrors.NewWithTrace(
					fmt.Errorf(
						"%w: %s, claimed by %s and %s",
						openapiErrors.ErrDuplicateOperationId,
						operationId,
						existing,
						name,
					),
					operationId,
				)
			}
			operationIds[operationId] = name

			if err := setOperation(pathItem, added.method, added.operation, document.Openapi); err != nil {
				return altshiftErrors.New(fmt.Errorf("set operation (%s): %w", name, err), name)
			}
		}
	}

	for _, name := range slices.Sorted(maps.Keys(fragment.Schemas)) {
		if _, ok := document.Components.Schemas[name]; ok {
			return conflict("schema", name)
		}
		document.Components.Schemas[name] = fragment.Schemas[name]
	}

	for _, name := range slices.Sorted(maps.Keys(fragment.SecuritySchemes)) {
		if _, ok := document.Components.SecuritySchemes[name]; ok {
			return conflict("security scheme", name)
		}
		if document.Components.SecuritySchemes == nil {
			document.Components.SecuritySchemes = make(map[string]*openapiTypes.SecurityScheme)
		}
		document.Components.SecuritySchemes[name] = fragment.SecuritySchemes[name]
	}

	for _, tag := range fragment.Tags {
		if tag == nil {
			return altshiftErrors.NewWithTrace(nil_error.New("fragment tag"))
		}
		if slices.ContainsFunc(document.Tags, func(other *openapiTypes.Tag) bool { return other != nil && other.Name == tag.Name }) {
			return conflict("tag", tag.Name)
		}
		// Clipped, so that a list of tags the configuration's caller still holds is not written into.
		document.Tags = append(slices.Clip(document.Tags), tag)
	}

	return nil
}

// checkSecurity refuses a document with an operation requiring a scheme it does not declare.
func checkSecurity(document *openapiTypes.Document) error {
	for _, path := range slices.Sorted(maps.Keys(document.Paths)) {
		for _, held := range operationsOf(document.Paths[path]) {
			for _, requirement := range held.operation.Security {
				for name := range requirement {
					if _, ok := document.Components.SecuritySchemes[name]; !ok {
						return altshiftErrors.NewWithTrace(
							fmt.Errorf("%w: %s, required by %s %s", openapiErrors.ErrUnknownSecurityScheme, name, held.method, path),
							name,
						)
					}
				}
			}
		}
	}

	return nil
}
