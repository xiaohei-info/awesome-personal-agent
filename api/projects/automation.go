package projects

import (
	"bytes"
	"encoding/json"
	"net/http"

	"github.com/xiaohei-info/awesome-personal-agent/api/core"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/authz"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/command"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	kpacks "github.com/xiaohei-info/awesome-personal-agent/kernel/packs"
)

// automationRoutes are a project's automatic-progression settings and their draft (W29, §6.5, Appendix B.2):
//
//	GET/PUT /settings/projects/{id}/automation   {"autonomy": {"<row>": "auto"|"owner"}, "role_executor"?: {"<role>": "<executor>"|["<executor>", ...]},
//	                                              "small_change"?: {...}, "release_train"?: {...}, "draft"?: "<draft id>"}
//	                                             (the response adds "effective", "draft" and "known_roles")
//	PUT    /projects/{id}/automation-draft        the same settings plus "reason": an Agent's proposal, pending the owner
//	DELETE /projects/{id}/automation-draft?draft=<draft id>
//
// The settings are owner-only, reading too (the command project.automation; Web needs a recently entered password to
// write). PUT replaces the settings as a whole: a field left out is cleared (back to the global mapping and the
// defaults); with draft it also confirms that pending draft. The draft routes are project.automation.propose ("Organize
// items") and project.automation.discard ("Decide for me"); a draft never takes effect by itself.
func (a *api) automationRoutes(r *core.Router) {
	r.Handle(core.Route{Method: "GET", Path: "/settings/projects/{id}/automation", Handler: core.Gate(a.st, authz.GroupOwner, "/projects", a.getAutomation)})
	r.Handle(core.Route{Method: "PUT", Path: "/settings/projects/{id}/automation", MaxBody: 64 << 10, Handler: a.setAutomation})
	r.Handle(core.Route{Method: "PUT", Path: "/projects/{id}/automation-draft", MaxBody: 64 << 10, Handler: readable(a.proposeAutomation)})
	r.Handle(core.Route{Method: "DELETE", Path: "/projects/{id}/automation-draft", MaxBody: 1, Handler: readable(a.discardAutomation)})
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
		roles = map[string]domain.ExecutorPool{}
	}
	known := []string{}
	presets := []kpacks.AutomationPreset{}
	if a.ps != nil {
		list := a.ps.List()
		known = kpacks.PlaybookRoles(list)
		presets = kpacks.AutomationPresets(list)
	}
	// The effective values (defaults filled in) are given beside what is set, so the page can show the defaults; the
	// pending draft (null without one) beside both, so the page can show what it would change; the roles the loaded
	// playbooks declare, so the page can offer them; the pure-data presets packs declare, for "Fill from preset".
	return core.WriteJSON(w, http.StatusOK, map[string]any{"id": p.ID, "autonomy": rows, "role_executor": roles,
		"small_change": p.SmallChange, "release_train": p.ReleaseTrain,
		"effective": map[string]any{"small_change": p.SmallChange.Effective(), "release_train": p.ReleaseTrain.Effective()},
		"draft":     p.AutomationDraft, "known_roles": known, "automation_presets": presets})
}

// settingsBody decodes the whole settings strictly: autonomy replaces the project's overrides as a whole, so it must be
// sent; a body without it, or with an unknown field, would otherwise clear every override silently. {"autonomy": {}}
// clears them on purpose. extra names the one optional field the route adds (draft or reason).
func settingsBody(r *http.Request, extra string) (map[string]any, error) {
	var body json.RawMessage
	if err := core.DecodeJSON(r, &body); err != nil {
		return nil, err
	}
	var in struct {
		Autonomy     *map[string]string             `json:"autonomy"`
		RoleExecutor map[string]domain.ExecutorPool `json:"role_executor,omitempty"`
		SmallChange  *domain.SmallChange            `json:"small_change,omitempty"`
		ReleaseTrain *domain.ReleaseTrain           `json:"release_train,omitempty"`
		Draft        *string                        `json:"draft,omitempty"`
		Reason       *string                        `json:"reason,omitempty"`
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	err := dec.Decode(&in)
	if err != nil || in.Autonomy == nil || in.Draft != nil && extra != "draft" || in.Reason != nil && extra != "reason" {
		return nil, domain.NewError(domain.CodeInvalidRequest, "the body must carry autonomy, with optional role_executor, small_change, release_train and "+extra+", and no other fields",
			"send every override of the project in autonomy; send {\"autonomy\": {}} for none")
	}
	out := map[string]any{"id": r.PathValue("id"), "autonomy": *in.Autonomy, "role_executor": in.RoleExecutor,
		"small_change": in.SmallChange, "release_train": in.ReleaseTrain}
	if in.Draft != nil {
		out["draft"] = *in.Draft
	}
	if in.Reason != nil {
		out["reason"] = *in.Reason
	}
	return out, nil
}

func (a *api) do(r *http.Request, p *core.Principal, cmd string, in map[string]any) error {
	raw, err := json.Marshal(in)
	if err != nil {
		return err
	}
	_, err = a.x.Do(r.Context(), command.Request{Identity: p.Identity, Command: cmd, Input: raw, IdemKey: r.Header.Get(IdempotencyHeader), WebURL: p.WebURL})
	return err
}

func (a *api) setAutomation(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
	in, err := settingsBody(r, "draft")
	if err != nil {
		return err
	}
	if err := a.do(r, p, "project.automation", in); err != nil {
		return err
	}
	return a.getAutomation(w, r, p)
}

// proposeAutomation answers with the stored draft.
func (a *api) proposeAutomation(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
	in, err := settingsBody(r, "reason")
	if err != nil {
		return err
	}
	if err := a.do(r, p, "project.automation.propose", in); err != nil {
		return err
	}
	pr, err := a.view(r, r.PathValue("id"))
	if err != nil {
		return err
	}
	return core.WriteJSON(w, http.StatusOK, map[string]any{"id": pr.ID, "draft": pr.AutomationDraft})
}

func (a *api) discardAutomation(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
	id := r.PathValue("id")
	if err := a.do(r, p, "project.automation.discard", map[string]any{"id": id, "draft": r.URL.Query().Get("draft")}); err != nil {
		return err
	}
	return core.WriteJSON(w, http.StatusOK, map[string]any{"id": id, "draft": nil})
}
