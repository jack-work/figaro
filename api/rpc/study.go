package rpc

// StudyRequest with an empty FormID on figaro.study lists.
type StudyRequest struct {
	FormID string   `json:"form_id,omitempty"`
	Keys   []string `json:"keys,omitempty"`
}

type StudyResponse struct {
	OK      bool     `json:"ok"`
	Studies []string `json:"studies"`
}

// CastRequest: exactly one of FormID (an existing role) or RolePatch (a new
// role; the server folds target-aria in).
type CastRequest struct {
	FormID    string     `json:"form_id,omitempty"`
	RolePatch *FormPatch `json:"role_patch,omitempty"`
	Outfits   []string   `json:"outfits,omitempty"`
}

type CastResponse struct {
	RoleID      string   `json:"role_id"`
	Studied     bool     `json:"studied"` // newly studied by this call
	Patched     bool     `json:"patched"` // target-aria points here
	Withheld    string   `json:"study_withheld,omitempty"`
	Warnings    []string `json:"warnings,omitempty"`
	RoleStudies []string `json:"role_studies,omitempty"`
}

const CapRoleStudies Capability = "cast.role_studies"
