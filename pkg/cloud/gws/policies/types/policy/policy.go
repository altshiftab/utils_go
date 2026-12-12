// Package policy is the Cloud Identity Policy API's Policy: the value of one Workspace setting for
// the users a query selects.
package policy

import "encoding/json/jsontext"

// The policy types the API reports.
const (
	// TypeAdmin is a policy an administrator set.
	TypeAdmin = "ADMIN"
	// TypeSystem is Google's default, standing where no administrator has set the setting.
	TypeSystem = "SYSTEM"
)

type Policy struct {
	// Name is the policy's identifier, policies/{policy}.
	Name string `json:"name,omitzero"`
	// Customer is customers/{customerId}.
	Customer    string       `json:"customer,omitzero"`
	PolicyQuery *PolicyQuery `json:"policyQuery,omitzero"`
	Setting     *Setting     `json:"setting,omitzero"`
	// Type is TypeAdmin or TypeSystem.
	Type string `json:"type,omitzero"`
}

// PolicyQuery says whom a policy applies to.
type PolicyQuery struct {
	// Query is a CEL expression over organizational units, groups and licenses.
	Query string `json:"query,omitzero"`
	// OrgUnit is orgUnits/{orgUnitId}, the one organizational unit the query targets.
	OrgUnit string `json:"orgUnit,omitzero"`
	// Group is groups/{groupId}, set only when the query targets one group.
	Group string `json:"group,omitzero"`
	// SortOrder orders the customer's policies of one setting type; no two of them share a value.
	SortOrder float64 `json:"sortOrder,omitzero"`
}

// Setting is one setting's type and value.
type Setting struct {
	// Type is settings/{setting type}, such as settings/security.two_step_verification_enforcement.
	Type string `json:"type,omitzero"`
	// Value holds the setting's fields as the API sends them, which differ from one type to another.
	Value jsontext.Value `json:"value,omitzero"`
}
