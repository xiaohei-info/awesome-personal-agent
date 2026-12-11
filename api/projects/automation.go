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
//	GET/PUT /settings/projects/{id}/automation   {"autonomy": {"<row>": "auto"|"owner"}}
//
// Owner-only, reading too (the command project.automation; Web needs a recently entered password to write).
func (a *api) automationRoutes(r *core.Router) {
	r.Handle(core.Route{Method: "GET", Path: "/settings/projects/{id}/automation", Handler: core.Gate(a.st, authz.GroupOwner, "/projects", a.getAutomation)})
	r.Handle(core.Route{Method: "PUT", Path: "/settings/projects/{id}/automation", MaxBody: 64 << 10, Handler: a.setAutomation})
}

func (a *api) getAutomation(w http.ResponseWriter, r *http.Request, _ *core.Principal) error {
	p, err := a.view(r, r.PathValue("id"))
	if err != nil {
		return err
	}
	rows := p.Autonomy
	if rows == nil {
		rows = map[string]string{}
	}
	return core.WriteJSON(w, http.StatusOK, map[string]any{"id": p.ID, "autonomy": rows})
}

func (a *api) setAutomation(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
	var body json.RawMessage
	if err := core.DecodeJSON(r, &body); err != nil {
		return err
	}
	// autonomy replaces the project's overrides as a whole, so it must be sent: a body without it, or with an unknown
	// field, would otherwise clear every override silently. {"autonomy": {}} clears them on purpose.
	var in struct {
		Autonomy *map[string]string `json:"autonomy"`
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil || in.Autonomy == nil {
		return domain.NewError(domain.CodeInvalidRequest, "the body must be {\"autonomy\": {...}} with no other fields",
			"send every override of the project in autonomy; send {\"autonomy\": {}} to clear them")
	}
	raw, err := json.Marshal(map[string]any{"id": r.PathValue("id"), "autonomy": *in.Autonomy})
	if err != nil {
		return err
	}
	if _, err := a.x.Do(r.Context(), command.Request{Identity: p.Identity, Command: "project.automation", Input: raw}); err != nil {
		return err
	}
	return a.getAutomation(w, r, p)
}
