package gatewaytest

import (
	"slices"
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/USA-RedDragon/talaria/hub/internal/gateway"
)

// maxTitle is SessionDB.MAX_TITLE_LENGTH in hermes_state.py.
const maxTitle = 100

func validEffort(v string) bool {
	v = strings.ToLower(strings.TrimSpace(v))
	return v == "false" || v == "disabled" ||
		slices.Contains([]string{"none", "minimal", "low", "medium", "high", "xhigh", "max", "ultra"}, v)
}

// RequireConfirm makes session.mutate ask for a confirmation token
// before it commits these models.
func (g *Gateway) RequireConfirm(models ...string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.ConfirmModels = models
}

// BumpRevision moves a session's revision, as another client's change does.
func (g *Gateway) BumpRevision(id string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.sessions[id].Revision++
}

// hMutate follows gateway/session_mutations.py and hermes_state_mutations.py
// for the operations the hub sends.
func (g *Gateway) hMutate(_ *conn, p map[string]any) (any, string, func()) {
	if gate := g.compressGate; gate != nil && str(p, kOperation) == gateway.OpCompress {
		// Hermes takes a while to summarize: wait without the lock.
		g.mu.Unlock()
		<-gate
		g.mu.Lock()
	}
	rid := str(p, "request_id")
	g.mutateIDs = append(g.mutateIDs, rid)
	// An exact retry is answered with the receipt of the first, before any
	// fence is looked at, as Hermes does (prepare_mutation).
	if done, ok := g.receipts[rid]; ok && rid != "" {
		// Hermes keys the receipt on the fences too: the same request id with other fences is another
		// request (admission_conflict), not a retry (persistence/authority/runtime.py mutation_receipt_key).
		if fences, _ := g.receiptFences[rid]; fences != fenceOf(p) {
			return nil, "admission_conflict", nil
		}
		return done, "", nil
	}
	s, op, payload, reason := g.mutateParams(p)
	if reason != "" {
		return nil, reason, nil
	}
	if op == gateway.OpModel {
		res, reason := g.pickModel(s, payload)
		if reason == "" && isApplied(res) {
			g.remember(rid, res)
			if rid != "" {
				if g.receiptFences == nil {
					g.receiptFences = map[string]string{}
				}
				g.receiptFences[rid] = fenceOf(p)
			}
		}
		return res, reason, nil
	}
	result := map[string]any{kSessionID: s.ID, kOperation: op}
	if reason := g.applyMutation(s, op, payload, result); reason != "" {
		return nil, reason, nil
	}
	s.Revision++
	result[kRevision], result[kExecGen] = s.Revision, s.Generation
	g.publishLocked(s, gateway.UpdatedEvent, result)
	if op == gateway.OpDelete {
		delete(g.sessions, s.ID)
	}
	return result, "", nil
}

// MutateRequestIDs are the request ids of every session.mutate the gateway
// received, in order.
func (g *Gateway) MutateRequestIDs() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.mutateIDs)
}

// remember keeps the receipt of a mutation that committed. g.mu is held.
func (g *Gateway) remember(rid string, res any) {
	if rid == "" {
		return
	}
	if g.receipts == nil {
		g.receipts = map[string]any{}
	}
	g.receipts[rid] = res
}

// isApplied reports whether a model pick's answer is a commit, not a
// question or a deferral.
func isApplied(res any) bool {
	m, ok := res.(map[string]any)
	return ok && m[kStatus] == nil
}

// mutateParams validates the envelope of a mutation and its fences.
func (g *Gateway) mutateParams(p map[string]any) (*Session, string, map[string]any, string) {
	// The keys besides expected_generation (gateway/session_mutations.py
	// _FIELDS), and the operations that need it (hermes_state_runtime.py).
	fields := []string{"expected_revision", kOperation, kPayload, "request_id", kSessionID}
	fenced := []string{gateway.OpDelete, gateway.OpModel, kReasoning, gateway.OpRewind, gateway.OpBranch, gateway.OpCompress}
	got := slices.DeleteFunc(keys(p), func(k string) bool { return k == "expected_generation" })
	s := g.sessions[str(p, kSessionID)]
	if !slices.Equal(got, fields) {
		return nil, "", nil, errInvalidParams
	}
	if s == nil {
		return nil, "", nil, gateway.ReasonNotFound
	}
	op := str(p, kOperation)
	payload, ok := p[kPayload].(map[string]any)
	rev, revOK := num(p, "expected_revision")
	gen, genOK := num(p, "expected_generation")
	if !ok || !revOK || rev < 0 || (slices.Contains(fenced, op) && !genOK) {
		return nil, "", nil, errInvalidParams
	}
	if rev != s.Revision {
		return nil, "", nil, gateway.ReasonRevisionConflict
	}
	if genOK && gen != s.Generation {
		return nil, "", nil, gateway.ReasonStaleGeneration
	}
	return s, op, payload, ""
}

// applyMutation performs one non-model operation and returns a failure reason.
func (g *Gateway) applyMutation(s *Session, op string, payload, result map[string]any) string {
	switch op {
	case gateway.OpRename:
		title, ok := payload[kTitle].(string)
		if len(payload) != 1 || !ok {
			return errInvalidParams
		}
		title = strings.TrimSpace(title)
		if utf8.RuneCountInString(title) > maxTitle {
			return errInternal
		}
		for _, o := range g.sessions {
			if o != s && title != "" && o.Title == title {
				return errInternal
			}
		}
		s.Title = title
		result[kTitle] = title
	case gateway.OpArchive:
		archived, ok := payload["archived"].(bool)
		if len(payload) != 1 || !ok {
			return errInvalidParams
		}
		s.Archived = archived
		result["archived"] = archived
	case gateway.OpDelete:
		if len(payload) != 0 && (len(payload) != 1 || payload["rollback"] != true) {
			return errInvalidParams
		}
		for _, a := range s.Pending {
			if a.Status == gateway.AdmissionUnknown {
				return gateway.ReasonUnknownExecution
			}
		}
		if s.Running || len(s.Pending) > 0 {
			return gateway.ReasonSessionBusy
		}
		result["deleted_ids"] = []string{s.ID}
	case gateway.OpRewind:
		return g.rewind(s, payload, result)
	case gateway.OpBranch:
		return g.branch(s, payload, result)
	case gateway.OpCompress:
		return g.compress(s, payload, result)
	case "workspace":
		cwd, ok := payload["cwd"].(string)
		if len(payload) != 1 || !ok || !strings.HasPrefix(cwd, "/") {
			return errInvalidParams
		}
		s.CWD = cwd
		result["cwd"] = cwd
	default:
		return errInvalidParams
	}
	return ""
}

func (g *Gateway) pickModel(s *Session, payload map[string]any) (any, string) {
	for k, v := range payload {
		if sv, ok := v.(string); !ok || strings.TrimSpace(sv) == "" ||
			!slices.Contains([]string{kModel, kProvider, "confirm", kReasoning}, k) {
			return nil, errInvalidParams
		}
	}
	model, provider := str(payload, kModel), str(payload, kProvider)
	found := false
	for _, pr := range g.Providers {
		if (provider == "" || pr.Slug == provider) && slices.Contains(pr.Models, model) {
			found, provider = true, pr.Slug
		}
	}
	if !found {
		return nil, gateway.ReasonModelResolution
	}
	if slices.Contains(g.ConfirmModels, model) && str(payload, "confirm") != "tok-"+model {
		return map[string]any{"status": "confirmation_required", "confirm_required": true, "confirm": "tok-" + model,
			"target_model": model, "target_provider": provider, "confirm_message": model + " costs more per message.",
			"warnings": []any{}}, ""
	}
	if s.Running {
		return map[string]any{kSessionID: s.ID, kOperation: gateway.OpModel, kStatus: "deferred", kModel: model,
			kProvider: provider}, ""
	}
	s.Model, s.Provider = model, provider
	s.Revision++
	result := map[string]any{kSessionID: s.ID, kOperation: gateway.OpModel, kRevision: s.Revision, kExecGen: s.Generation,
		kModel: model, kProvider: provider}
	g.publishLocked(s, gateway.UpdatedEvent, result)
	g.publishLocked(s, gateway.InfoEvent, g.infoLocked(s, false))
	return result, ""
}

// setReasoning is config.set key=reasoning
// (gateway/session_tui_config.py _set_command_setting), which commits the
// fenced reasoning mutation itself.
func (g *Gateway) setReasoning(s *Session, p map[string]any) (any, string, func()) {
	if !onlyKeys(p, kSessionID, "profile", "key", "value", kScope) {
		return nil, errInvalidParams, nil
	}
	v := str(p, "value")
	switch {
	case v == gateway.ReasoningReset:
		s.Effort = ""
	case validEffort(v):
		s.Effort = strings.ToLower(v)
	default:
		return nil, errInvalidParams, nil
	}
	s.Revision++
	g.publishLocked(s, gateway.InfoEvent, g.infoLocked(s, false))
	g.publishLocked(s, gateway.UpdatedEvent, map[string]any{kSessionID: s.ID, kRevision: s.Revision, kExecGen: s.Generation,
		kOperation: kReasoning, "effort": v})
	return map[string]any{"key": gateway.ReasoningKey, "value": v, kScope: kSession}, "", nil
}

// hModelOptions follows gateway/session_config.py model_options.
func (g *Gateway) hModelOptions(_ *conn, p map[string]any) (any, string, func()) {
	if !onlyKeys(p, kSessionID, "profile", "explicit_only", "include_unconfigured", "refresh") {
		return nil, errInvalidParams, nil
	}
	model, provider := "", ""
	if s := g.sessions[str(p, kSessionID)]; s != nil {
		model, provider = s.Model, s.Provider
	}
	rows := make([]map[string]any, 0, len(g.Providers))
	for _, pr := range g.Providers {
		caps := map[string]any{}
		for m, c := range pr.Capabilities {
			caps[m] = map[string]any{"fast": false, kReasoning: c.Reasoning}
		}
		rows = append(rows, map[string]any{"slug": pr.Slug, "name": pr.Name, "models": pr.Models,
			"total_models": len(pr.Models), "is_current": pr.Slug == provider, "authenticated": pr.Authenticated,
			"unavailable_models": pr.UnavailableModels, "capabilities": caps})
	}
	return map[string]any{"providers": rows, kModel: model, kProvider: provider}, "", nil
}

// compress follows gateway/session_mutations.py for a compress: the
// payload is the raw argument as "focus", a --preview only reports, and
// otherwise the transcript's older messages become one summary.
func (g *Gateway) compress(s *Session, payload, result map[string]any) string {
	focus, _ := payload["focus"].(string)
	for k := range payload {
		if k != "focus" {
			return errInvalidParams
		}
	}
	if s.Running {
		return gateway.ReasonSessionBusy
	}
	g.compressed = append(g.compressed, focus)
	if strings.Contains(focus, "--preview") {
		result["status"] = "preview"
		result["lines"] = []string{"Would compress " + strconv.Itoa(len(s.Messages)) + " messages"}
		return ""
	}
	headline := "Compressed: " + strconv.Itoa(len(s.Messages)) + " → 1 messages"
	summary := map[string]any{"headline": headline, "note": nil}
	summary["token_line"] = "Approx request size: ~100 → ~10 tokens"
	result["summary"] = summary
	if g.compressHandoff != "" {
		// Hermes commits the summary in place: the rows before the last keep become one handoff row,
		// and no status event tells viewers (the mutation's own updated event is all they get).
		row := map[string]any{kRole: roleUser, kText: g.compressHandoff,
			kDisplayMeta: Authored("hermes", "compaction")}
		tail := s.Messages[max(0, len(s.Messages)-g.compressKeep):]
		s.Messages = append([]map[string]any{row}, tail...)
	}
	return ""
}

// CompressInto makes a compress mutation commit as Hermes does: the rows
// before the last keep become one handoff row (handoff is its text).
func (g *Gateway) CompressInto(handoff string, keep int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.compressHandoff, g.compressKeep = handoff, keep
}

// Authored is the display_metadata of a row written by by, with the kind of
// what Hermes wrote when there is one.
func Authored(by, kind string) map[string]any {
	a := map[string]any{"by": by}
	if kind != "" {
		a["kind"] = kind
	}
	return map[string]any{"authorship": a}
}

// Compact rewrites a session as Hermes does when a turn compacts its own
// context: the rows before the last keep become one handoff row stored
// with the compaction authorship, the revision moves, and viewers get the
// compacted status.
func (g *Gateway) Compact(sessionID, handoff string, keep int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	s := g.sessions[sessionID]
	row := map[string]any{kRole: roleUser, kText: handoff,
		kDisplayMeta: Authored("hermes", "compaction")}
	tail := s.Messages[max(0, len(s.Messages)-keep):]
	s.Messages = append([]map[string]any{row}, tail...)
	s.Revision++
	g.publishLocked(s, "status.update", map[string]any{"kind": "compacted", "text": "Compacted"})
}

// Compressions lists the focus arguments of the compress mutations.
func (g *Gateway) Compressions() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.compressed)
}

// HoldCompress makes compress mutations wait, as Hermes does while it
// summarizes, until the returned release is called.
func (g *Gateway) HoldCompress() (release func()) {
	g.mu.Lock()
	defer g.mu.Unlock()
	gate := make(chan struct{})
	g.compressGate = gate
	var once sync.Once
	return func() { once.Do(func() { close(gate) }) }
}

// fenceOf is the fences a session.mutate request carries, as one comparable value.
func fenceOf(p map[string]any) string {
	rev, _ := num(p, "expected_revision")
	gen, _ := num(p, "expected_generation")
	return strconv.FormatInt(rev, 10) + "/" + strconv.FormatInt(gen, 10)
}
