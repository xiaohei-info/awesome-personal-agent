// Package flows is the HTTP group of flows (Appendix B.2, design §7.3, W29): POST/GET /flows, GET /flows/{id},
// GET /flows/{id}/plan, /plan/units/{unit}, /plan/revisions, POST /flows/{id}/permits|pause|resume|stop|budget|failover|roles|amend,
// GET /turns/{id}/obligations, POST /turns/{id}/result|ended, POST /permits/{id}/revoke.
//
// No business rule lives here: writes map to the kernel commands flow.start, flow.permit, flow.pause, flow.resume,
// flow.stop, flow.budget, flow.failover, flow.roles, flow.amend, flow.report, flow.turn_ended and permit.revoke; authorization (turn executor
// 4, allowed executors 21, card 23), validation and idempotency are the command pipeline's. Reads go through the flow
// engine's read functions (observers may read). The body field version of a permit is passed as subject_version:
// version is a kernel-maintained input key.
package flows

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/xiaohei-info/awesome-personal-agent/api/core"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/auth"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/command"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/proactive/flow"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

// IdempotencyHeader carries an idempotency key.
const IdempotencyHeader = "Idempotency-Key"

// Routes returns the flows group. x must have the flow, decisions and items commands registered; fl reads the flows.
func Routes(st *store.Store, x *command.Executor, fl *flow.Service) core.RouteGroup {
	h := &handlers{st: st, x: x, fl: fl}
	return func(r *core.Router) {
		r.Handle(core.Route{Method: "POST", Path: "/flows", Handler: h.start})
		r.Handle(core.Route{Method: "GET", Path: "/flows", Handler: readable(h.list)})
		r.Handle(core.Route{Method: "GET", Path: "/flows/{id}", Handler: readable(h.show)})
		r.Handle(core.Route{Method: "POST", Path: "/flows/{id}/permits", Handler: h.write("flow.permit", "id", http.StatusOK, renameVersion)})
		r.Handle(core.Route{Method: "POST", Path: "/flows/{id}/pause", Handler: h.write("flow.pause", "id", http.StatusOK, nil)})
		r.Handle(core.Route{Method: "POST", Path: "/flows/{id}/resume", Handler: h.write("flow.resume", "id", http.StatusOK, nil)})
		r.Handle(core.Route{Method: "POST", Path: "/flows/{id}/stop", Handler: h.write("flow.stop", "id", http.StatusOK, nil)})
		r.Handle(core.Route{Method: "POST", Path: "/flows/{id}/budget", Handler: h.write("flow.budget", "id", http.StatusOK, nil)})
		r.Handle(core.Route{Method: "POST", Path: "/flows/{id}/failover", Handler: h.write("flow.failover", "id", http.StatusOK, nil)})
		r.Handle(core.Route{Method: "POST", Path: "/flows/{id}/roles", Handler: h.write("flow.roles", "id", http.StatusOK, nil)})
		r.Handle(core.Route{Method: "GET", Path: "/flows/{id}/plan", Handler: readable(h.plan)})
		r.Handle(core.Route{Method: "GET", Path: "/flows/{id}/plan/units/{unit}", Handler: readable(h.planUnit)})
		r.Handle(core.Route{Method: "GET", Path: "/flows/{id}/plan/revisions", Handler: readable(h.planRevisions)})
		r.Handle(core.Route{Method: "POST", Path: "/flows/{id}/amend", MaxBody: flow.MaxAttachBytes + 1024, Handler: h.write("flow.amend", "id", http.StatusOK, nil)})
		r.Handle(core.Route{Method: "GET", Path: "/turns/{id}/obligations", Handler: readable(h.obligations)})
		r.Handle(core.Route{Method: "POST", Path: "/turns/{id}/result", MaxBody: flow.MaxResultBytes + flow.MaxAttachBytes + 1024, Handler: h.write("flow.report", "id", http.StatusOK, asResult)})
		r.Handle(core.Route{Method: "POST", Path: "/turns/{id}/ended", Handler: h.write("flow.turn_ended", "id", http.StatusOK, nil)})
		r.Handle(core.Route{Method: "POST", Path: "/permits/{id}/revoke", Handler: h.write("permit.revoke", "id", http.StatusOK, nil)})
	}
}

type handlers struct {
	st *store.Store
	x  *command.Executor
	fl *flow.Service
}

// readable refuses ext and webhook credentials: they serve other purposes and cannot read the ledger (as the other read routes).
func readable(h core.Handler) core.Handler {
	return func(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
		if p.Caller.Kind == auth.Ext || p.Caller.Kind == auth.Webhook {
			return domain.NewError(domain.CodePermissionDenied, "credential kind cannot read the ledger", "use an owner or agent credential")
		}
		return h(w, r, p)
	}
}

func (h *handlers) show(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
	var v flow.View
	if err := h.st.View(r.Context(), func(tx *store.Tx) (err error) { v, err = h.fl.Show(tx, r.PathValue("id")); return }); err != nil {
		return err
	}
	return core.WriteJSON(w, http.StatusOK, v)
}

func (h *handlers) list(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
	q := r.URL.Query()
	var out []flow.Summary
	if err := h.st.View(r.Context(), func(tx *store.Tx) (err error) {
		out, err = flow.List(tx, q.Get("project"), domain.Phase(q.Get("phase")))
		return
	}); err != nil {
		return err
	}
	return core.WriteJSON(w, http.StatusOK, map[string]any{"flows": out})
}

// limitOf reads the optional limit query parameter (the range is the flow engine's).
func limitOf(q url.Values) (int, error) {
	v := q.Get("limit")
	if v == "" {
		return 0, nil
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 1 {
		return 0, domain.NewError(domain.CodeInvalidRequest, "limit must be a positive integer", "send a number between 1 and 500")
	}
	return n, nil
}

func (h *handlers) plan(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
	q := r.URL.Query()
	n, err := limitOf(q)
	if err != nil {
		return err
	}
	var v flow.PlanView
	if err := h.st.View(r.Context(), func(tx *store.Tx) (err error) {
		v, err = h.fl.PlanView(tx, r.PathValue("id"), flow.PlanFilter{State: q.Get("state"), Repo: q.Get("repo"), Cursor: q.Get("cursor"), Limit: n})
		return
	}); err != nil {
		return err
	}
	return core.WriteJSON(w, http.StatusOK, v)
}

func (h *handlers) planUnit(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
	var v flow.PlanUnitView
	if err := h.st.View(r.Context(), func(tx *store.Tx) (err error) {
		v, err = h.fl.PlanUnit(tx, r.PathValue("id"), r.PathValue("unit"))
		return
	}); err != nil {
		return err
	}
	return core.WriteJSON(w, http.StatusOK, v)
}

func (h *handlers) planRevisions(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
	q := r.URL.Query()
	n, err := limitOf(q)
	if err != nil {
		return err
	}
	var (
		revs []flow.PlanRevision
		next string
	)
	if err := h.st.View(r.Context(), func(tx *store.Tx) (err error) {
		revs, next, err = h.fl.PlanRevisions(tx, r.PathValue("id"), q.Get("cursor"), n)
		return
	}); err != nil {
		return err
	}
	out := map[string]any{"revisions": revs}
	if next != "" {
		out["next_cursor"] = next
	}
	return core.WriteJSON(w, http.StatusOK, out)
}

func (h *handlers) obligations(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
	var v flow.TurnObligationsView
	if err := h.st.View(r.Context(), func(tx *store.Tx) (err error) { v, err = h.fl.TurnObligations(tx, r.PathValue("id")); return }); err != nil {
		return err
	}
	return core.WriteJSON(w, http.StatusOK, v)
}

// renameVersion passes a permit's version as subject_version.
func renameVersion(body map[string]json.RawMessage) map[string]json.RawMessage {
	if v, ok := body["version"]; ok {
		delete(body, "version")
		body["subject_version"] = v
	}
	return body
}

// asResult wraps a turn result body as flow.report's input.
func asResult(body map[string]json.RawMessage) map[string]json.RawMessage {
	b, _ := json.Marshal(body)
	return map[string]json.RawMessage{"result": b}
}

// write hands the body to a command; idField is where the path id goes (the body may not carry it).
func (h *handlers) write(cmd, idField string, status int, shape func(map[string]json.RawMessage) map[string]json.RawMessage) core.Handler {
	return func(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
		body := map[string]json.RawMessage{}
		if r.ContentLength != 0 {
			if err := core.DecodeJSON(r, &body); err != nil {
				return err
			}
			if body == nil {
				return domain.NewError(domain.CodeInvalidRequest, "request body must be a JSON object", "send a single well-formed JSON object")
			}
		}
		if shape != nil {
			body = shape(body)
		}
		if idField != "" {
			for k := range body {
				if strings.EqualFold(k, idField) {
					return domain.NewError(domain.CodeInvalidRequest, "field "+k+" comes from the URL and cannot be in the body", "remove it from the body")
				}
			}
			body[idField], _ = json.Marshal(r.PathValue("id"))
		}
		return h.do(w, r, p, cmd, status, body)
	}
}

// start is flow.start with its base branches looked up first (flow.ResolveBases), those named and those the project's
// repositories set: a command cannot, it runs in a transaction. A start the caller may not make, or a malformed body, is
// the command's to refuse.
func (h *handlers) start(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
	var body map[string]json.RawMessage
	if err := core.DecodeJSON(r, &body); err != nil {
		return err
	}
	raw, err := json.Marshal(body)
	if err != nil {
		return err
	}
	var in struct {
		Item, Base string
		Bases      map[string]string
	}
	if json.Unmarshal(raw, &in) == nil &&
		h.st.View(r.Context(), func(tx *store.Tx) error { return h.x.Allowed(tx, p.Caller, "flow.start", raw) }) == nil {
		bases, err := h.fl.ResolveBases(r.Context(), in.Item, in.Base, in.Bases)
		if err != nil {
			return err
		}
		if len(bases) > 0 {
			for k := range body { // the command reads keys in any case
				if strings.EqualFold(k, "base") || strings.EqualFold(k, "bases") {
					delete(body, k)
				}
			}
			body["bases"], _ = json.Marshal(bases)
		}
	}
	return h.do(w, r, p, "flow.start", http.StatusCreated, body)
}

// do runs a command on body and writes its result.
func (h *handlers) do(w http.ResponseWriter, r *http.Request, p *core.Principal, cmd string, status int, body map[string]json.RawMessage) error {
	in, err := json.Marshal(body)
	if err != nil {
		return err
	}
	res, err := h.x.Do(context.WithoutCancel(r.Context()), command.Request{Identity: p.Identity, Command: cmd, Input: in,
		IdemKey: r.Header.Get(IdempotencyHeader), WebURL: p.WebURL})
	if err != nil {
		return err
	}
	if res.Replayed {
		status = http.StatusOK
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, err = w.Write(res.Value)
	return err
}
