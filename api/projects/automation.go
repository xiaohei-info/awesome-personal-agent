package projects

import (
	"bytes"
	"encoding/json"
	"net/http"

	"github.com/xiaohei-info/awesome-personal-agent/api/core"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/authz"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/command"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
)

// automationRoutes are a project's automatic-progression settings (W29, §6.5, Appendix B.2):
//
//	GET/PUT /settings/projects/{id}/automation   {"autonomy": {"<row>": "auto"|"owner"}, "role_executor"?: {"<role>": "<executor>"},
//	                                              "small_change"?: {...}, "release_train"?: {...}}
//
// Owner-only, reading too (the command project.automation; Web needs a recently entered password to write). PUT
// replaces the settings as a whole: a field left out is cleared (back to the global mapping and the defaults).
func (a *api) automationRoutes(r *core.Router) {
	r.Handle(core.Route{Method: "GET", Path: "/settings/projects/{id}/automation", Handler: core.Gate(a.st, authz.GroupOwner, "/projects", a.getAutomation)})
	r.Handle(core.Route{Method: "PUT", Path: "/settings/projects/{id}/automation", MaxBody: 64 << 10, Handler: a.setAutomation})
}

func (a *api) getAutomation(w http.ResponseWriter, r *http.Request, _ *core.Principal) error {
	p, err := a.view(r, r.PathValue("id"))
	if err != nil {
		return err
	}
	rows, roles := p.Autonomy, p.RoleExecutor
	if rows == nil {
		rows = map[string]string{}
	}
	if roles == nil {
		roles = map[string]string{}
	}
	// The effective values (defaults filled in) are given beside what is set, so the page can show the defaults.
	return core.WriteJSON(w, http.StatusOK, map[string]any{"id": p.ID, "autonomy": rows, "role_executor": roles,
		"small_change": p.SmallChange, "release_train": p.ReleaseTrain,
		"effective": map[string]any{"small_change": p.SmallChange.Effective(), "release_train": p.ReleaseTrain.Effective()}})
}

func (a *api) setAutomation(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
	var body json.RawMessage
	if err := core.DecodeJSON(r, &body); err != nil {
		return err
	}
	// autonomy replaces the project's overrides as a whole, so it must be sent: a body without it, or with an unknown
	// field, would otherwise clear every override silently. {"autonomy": {}} clears them on purpose.
	var in struct {
		Autonomy     *map[string]string   `json:"autonomy"`
		RoleExecutor map[string]string    `json:"role_executor,omitempty"`
		SmallChange  *domain.SmallChange  `json:"small_change,omitempty"`
		ReleaseTrain *domain.ReleaseTrain `json:"release_train,omitempty"`
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil || in.Autonomy == nil {
		return domain.NewError(domain.CodeInvalidRequest, "the body must carry autonomy, with optional role_executor, small_change and release_train, and no other fields",
			"send every override of the project in autonomy; send {\"autonomy\": {}} to clear them")
	}
	raw, err := json.Marshal(map[string]any{"id": r.PathValue("id"), "autonomy": *in.Autonomy, "role_executor": in.RoleExecutor,
		"small_change": in.SmallChange, "release_train": in.ReleaseTrain})
	if err != nil {
		return err
	}
	if _, err := a.x.Do(r.Context(), command.Request{Identity: p.Identity, Command: "project.automation", Input: raw}); err != nil {
		return err
	}
	return a.getAutomation(w, r, p)
}
