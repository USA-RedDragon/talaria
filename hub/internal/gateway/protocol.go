// Package gateway is a client for the Hermes Agent gateway's canonical
// session WebSocket (/api/ws, JSON-RPC 2.0, one JSON object per message),
// pinned to Hermes v0.23.1.
package gateway

import (
	"encoding/json"
	"strings"
)

// HermesVersion is the Hermes Agent release this client was checked against.
const HermesVersion = "v0.23.5"

// Wire names from gateway/session_contract.py and hermes_cli/gateway_client.py.
const (
	Subprotocol    = "hermes-gateway-v1"
	TicketPrefix   = "hermes-gateway-ticket."
	ReadyEvent     = "gateway.ready"
	ReplayGapEvent = "session.replay_gap"
	// SuccessorReadyEvent is the event a Hermes gateway that hands its
	// profile to the next one sends a socket whose dial asked for it
	// (SuccessorHintQuery) once that gateway is ready (Talaria Hermes patch
	// 0155). The socket stays open and goes on streaming the turns it
	// carries; the client opens its next socket to the gateway named in the
	// payload (SuccessorReady), moves its sessions there and then closes
	// this one, so no event pauses.
	SuccessorReadyEvent = "gateway.successor_ready"
)

// Methods of the canonical session contract
// (tui_gateway/contracts/canonical_sessions.py).
const (
	MethodSessionList   = "session.list"
	MethodSessionCreate = "session.create"
	MethodSessionResume = "session.resume"
	MethodPromptCancel  = "prompt.cancel"
	MethodResolveLost   = "prompt.resolve_unknown"
	MethodSessionDetach = "session.detach"
	MethodEventsSince   = "session.events.since"
	MethodPromptSubmit  = "prompt.submit"
	MethodInterrupt     = "session.interrupt"
	MethodSteer         = "session.steer"
	MethodApproval      = "approval.respond"
	MethodClarify       = "clarify.respond"
	MethodConfigSet     = "config.set"
	MethodConfigGet     = "config.get"
	MethodMutate        = "session.mutate"
	MethodModelOptions  = "model.options"
	MethodAttachBytes   = "image.attach_bytes"
	MethodFileAttach    = "file.attach"
)

// session.mutate operations (hermes_state_mutations.py validate_action).
const (
	OpRename  = "rename"
	OpArchive = "archive"
	OpDelete  = "delete"
	OpModel   = "model"
)

// Refusal reasons the hub acts on. A refusal is a JSON-RPC error whose
// message is the reason (gateway/session_controls.py _refusal_data).
const (
	ReasonRevisionConflict = "revision_conflict"
	ReasonStaleGeneration  = "stale_generation"
	ReasonSessionBusy      = "session_busy"
	ReasonUnknownExecution = "unknown_execution"
	ReasonInvalidParams    = "invalid_params"
	// ReasonInvalidCursor refuses a finished_after that is not one of this chat's.
	ReasonInvalidCursor   = "invalid_cursor"
	ReasonNotFound        = "not_found"
	ReasonModelResolution = "model_resolution_failed"
	// ReasonNoModel is session.create on a Hermes with no model set up.
	ReasonNoModel = "no_model_configured"
	// ReasonRuntimeDraining is the retryable refusal of a gateway that is
	// starting or retiring (gateway/session_authorities.py).
	ReasonRuntimeDraining = "runtime_draining"
	// ReasonPickSuperseded refuses the confirmation of a model pick that a
	// newer pick replaced (gateway/session_pick_supersede.py).
	ReasonPickSuperseded = "pick_superseded"
)

// Session events the hub reads besides the turn events.
const (
	UpdatedEvent = "session.updated"
	UsageEvent   = "session.usage"
)

// Approval choices (gateway/session_pending_controls.py).
const (
	ChoiceOnce    = "once"
	ChoiceSession = "session"
	ChoiceAlways  = "always"
	ChoiceDeny    = "deny"
	// ChoiceDevice is the sign-in grant card's grant for a computer.
	ChoiceDevice = "device"
)

// Event is the params of one "event" notification
// (gateway/session_events.py SessionEvents.publish).
type Event struct {
	Type                string          `json:"type"`
	SessionID           string          `json:"session_id"`
	Payload             json.RawMessage `json:"payload"`
	ReplayEpoch         string          `json:"replay_epoch"`
	Seq                 int64           `json:"seq"`
	ExecutionGeneration *int64          `json:"execution_generation,omitempty"`
	AdmissionID         string          `json:"admission_id,omitempty"`
	// CarriedFrom names the frame of the gateway that carries a turn
	// through a restart, when the gateway that took over relays that frame
	// under its own epoch and sequence (Talaria Hermes patch 0155). A client
	// that got the carrier's frame already drops it.
	CarriedFrom *Cursor `json:"carried_from,omitempty"`
}

// Cursor is a place in a session's event stream: an epoch and a sequence
// in it.
type Cursor struct {
	ReplayEpoch string `json:"replay_epoch"`
	Seq         int64  `json:"seq"`
}

// SuccessorReady is the payload of SuccessorReadyEvent: the listener
// address of the gateway that took over when it runs in another network
// namespace (the next pod of a rollout), else empty.
type SuccessorReady struct {
	Host string `json:"host,omitempty"`
	Port int    `json:"port,omitempty"`
}

// Session sources (CanonicalCreateParams.source). A session.list row
// carries the source of the surface that started the session.
const (
	SourceGUI = "gui"
	SourceCLI = "cli"
	SourceTUI = "tui"
	SourceACP = "acp"
)

// session.list scopes.
const (
	ScopeLive   = "live"
	ScopeStored = "stored"
)

// ListParams is session.list's params. IncludeHidden also lists archived
// and hidden sessions, with nothing in the row to tell them apart.
type ListParams struct {
	Scope         string `json:"scope"`
	Limit         int    `json:"limit"`
	IncludeHidden bool   `json:"include_hidden,omitempty"`
	// Picker adds the picker fields to each row, LastActiveAt among them.
	Picker bool `json:"picker,omitempty"`
	// SessionIDs, with the stored scope, lists only these sessions, looked up by id with no walk of the
	// history (1 to MaxSessionIDs ids). A Hermes from before it refuses the key as invalid_params.
	SessionIDs []string `json:"session_ids,omitempty"`
}

// MaxListLimit is the most rows one session.list asks for, the cap Hermes
// patch 0216 raised from 200: a deep read of every chat.
const MaxListLimit = 20000

// MaxSessionIDs is the most ids one ListParams.SessionIDs may name.
const MaxSessionIDs = 100

// ListRow is one session.list row.
type ListRow struct {
	SessionID    string   `json:"session_id"`
	ID           string   `json:"id"`
	Title        string   `json:"title"`
	Source       *string  `json:"source"`
	StartedAt    *float64 `json:"started_at"`
	MessageCount int      `json:"message_count"`
	Running      bool     `json:"running"`
	// LastActiveAt is when the session last changed, in Unix seconds; only
	// with ListParams.Picker, and nil when Hermes did not say.
	LastActiveAt *float64 `json:"last_active_at"`
	// CronJobID is the scheduled job a run session belongs to, only with
	// ListParams.Picker and on a row whose Source is "cron". A run the
	// scheduler fires has a local-<hash> id that does not name its job.
	CronJobID *string `json:"cron_job_id"`
	// Archived and Hidden are a live row's flags, from a Hermes with
	// CapSessionsChangedIDs; nil from one before it.
	Archived *bool `json:"archived"`
	Hidden   *bool `json:"hidden"`
}

// SessionsChangedEvent is the session-less event Hermes's change watcher sends every
// client when a chat's row moved (tui_gateway/change_watcher.py). With
// CapSessionsChangedIDs its payload says which (SessionsChanged).
const SessionsChangedEvent = "sessions.changed"

// CapSessionsChangedIDs is the runtime.describe capability of a Hermes whose
// sessions.changed carries running (always) and session_ids (unless unknown), and
// whose live session.list rows carry archived and hidden.
const CapSessionsChangedIDs = "sessions-changed-ids-v1"

// Keys of a sessions.changed payload.
const (
	KeySessionIDs = "session_ids"
	KeyRunning    = "running"
)

// SessionsChanged is a sessions.changed payload. SessionIDs are the chats whose rows
// moved since the last one, nil when Hermes cannot say (then every chat may have);
// Running is every chat with a turn running now, nil when it did not say.
type SessionsChanged struct {
	SessionIDs *[]string `json:"session_ids"`
	Running    *[]string `json:"running"`
}

// ListResult is session.list's result.
type ListResult struct {
	Sessions []ListRow `json:"sessions"`
	Scope    string    `json:"scope"`
}

// CreateParams is the subset of session.create's params the hub sends.
// RowCWD is the cwd recorded on the session's row when it differs from
// CWD, where the tools run.
type CreateParams struct {
	RequestID string `json:"request_id"`
	Source    string `json:"source"`
	CWD       string `json:"cwd,omitempty"`
	RowCWD    string `json:"row_cwd,omitempty"`
	// Synthetic marks a chat a test or e2e harness made, which the
	// companion skips; it stays a normal chat in every list.
	Synthetic bool `json:"synthetic,omitempty"`
}

// ResumeParams is session.resume's params.
type ResumeParams struct {
	SessionID string          `json:"session_id"`
	ForInput  bool            `json:"for_input,omitempty"`
	Promote   <-chan struct{} `json:"-"`
	// TailRows and TailBytes bound the rows the snapshot holds to the
	// newest ones (the rows' JSON within TailBytes); Hermes flags the
	// first row archived_truncated, with its row_id, when it left older
	// ones out, and the hub pages them with session.transcript. A Hermes
	// without them sends the whole transcript and the older rows stay in
	// it.
	TailRows  int `json:"tail_rows,omitempty"`
	TailBytes int `json:"tail_bytes,omitempty"`
}

// CapResumeTail is the runtime.describe capability of a Hermes whose
// session.resume takes tail_rows and tail_bytes.
const CapResumeTail = "resume-tail-window-v1"

const CapResumeForInput = "resume-for-input-v1"

// Resume window: how much of a chat's tail session.resume answers. A
// 30,000-row chat answered 12.8 MB per viewer, whose encoding held
// Hermes' loop for seconds.
const (
	ResumeTailRows  = 1500
	ResumeTailBytes = 512 << 10
)

// TailResumeParams is session.resume's params for a session, with the
// hub's tail window.
func TailResumeParams(sessionID string) ResumeParams {
	return ResumeParams{SessionID: sessionID, TailRows: ResumeTailRows, TailBytes: ResumeTailBytes}
}

// Prompt is one pending approval or clarify prompt.
type Prompt struct {
	Kind                string   `json:"kind"`
	PromptID            string   `json:"prompt_id"`
	ExecutionGeneration int64    `json:"execution_generation"`
	Choices             []string `json:"choices"`
	Command             *string  `json:"command,omitempty"`
	Description         *string  `json:"description,omitempty"`
	// Subagent is the goal of the subagent that asks, for an approval of a
	// subagent: it waits on the chat, not on one of its turns.
	Subagent    *string `json:"subagent,omitempty"`
	Question    *string `json:"question,omitempty"`
	MultiSelect bool    `json:"multi_select,omitempty"`
	// GrantSource names the source (such as github.com/owner/repo) a smart
	// approval card offers to allow for the whole chat: the card's "source"
	// choice grants it. Empty when the card offers none.
	GrantSource  *string `json:"grant_source,omitempty"`
	AlwaysExempt *string `json:"always_exempt,omitempty"`
	Scope        *string `json:"scope,omitempty"`
	// Rule and Reason are the parts of a smart approval card: the rule's
	// name, and the checker's reason in plain words (a ledger write adds
	// its entry and source as further lines). Description has the same
	// text as one string; an older Hermes sends only that.
	Rule   *string `json:"rule,omitempty"`
	Reason *string `json:"reason,omitempty"`
	// Timeout is how many seconds Hermes waits for the answer, 0 when it
	// did not say.
	Timeout float64 `json:"timeout_s,omitempty"`
	// LoginGrant is set on a card that asks to sign in with a saved login
	// on a site: its choices are once, device and deny.
	LoginGrant *LoginGrant `json:"login_grant,omitempty"`
	// PasskeyGrant is set on a card that asks to answer the site's WebAuthn
	// ceremonies with Talaria's own passkey: its choices are once, session,
	// device and deny.
	PasskeyGrant *PasskeyGrant `json:"passkey_grant,omitempty"`
}

// PasskeyGrant is the device plugin's description of a passkey request, as
// Hermes passes it in a prompt. Everything but DeviceID, RpID and Origin is
// a hint to show.
type PasskeyGrant struct {
	DeviceID   string `json:"device_id"`
	DeviceName string `json:"device_name,omitempty"`
	// RpID and Origin name the exact site whose WebAuthn ceremonies the
	// grant would answer.
	RpID   string `json:"rp_id"`
	Origin string `json:"origin"`
	// RpName is the site name the site sent when the passkey was made
	// ("IBM w3id"), "" when it sent none.
	RpName string `json:"rp_name,omitempty"`
	// Account is the site account the passkey signs in as, as the extension
	// knows it.
	Account string `json:"account,omitempty"`
	// JobID is the scheduled job whose run asked, "" for a chat.
	JobID string `json:"job_id,omitempty"`
}

// LoginGrant is the device plugin's description of a sign-in request, as
// Hermes passes it in a prompt. Everything but DeviceID and Host is a hint
// to show.
type LoginGrant struct {
	DeviceID   string `json:"device_id"`
	DeviceName string `json:"device_name,omitempty"`
	Host       string `json:"host"`
	// SavedLogins is nil when the plugin did not say.
	SavedLogins *int     `json:"saved_logins,omitempty"`
	Methods     []string `json:"methods,omitempty"`
	Method      string   `json:"method,omitempty"`
	Existing    string   `json:"existing,omitempty"`
	JobID       string   `json:"job_id,omitempty"`
	// PostHosts are the other sites the login form sends the login to.
	PostHosts []string `json:"post_hosts,omitempty"`
}

// Prompt kinds.
const (
	PromptApproval = "approval"
	PromptClarify  = "clarify"
)

// SnapshotInfo is the part of a snapshot's info, and of a session.info
// payload, the hub reads (gateway/session_local.py local_session_info and
// gateway/session_local_inventory.py snapshot_info). Usage has the shape of
// message.complete's usage (gateway/session_usage.py tui_usage).
type SnapshotInfo struct {
	Title           *string         `json:"title,omitempty"`
	Model           *string         `json:"model,omitempty"`
	Provider        *string         `json:"provider,omitempty"`
	CWD             *string         `json:"cwd,omitempty"`
	ReasoningEffort *string         `json:"reasoning_effort,omitempty"`
	ContextLength   *int64          `json:"context_length,omitempty"`
	Usage           json.RawMessage `json:"usage,omitempty"`
	// Vision says whether the session can read images (see Vision).
	Vision *bool `json:"-"`
}

// UnmarshalJSON reads each field on its own and skips one of an unexpected
// type, so a change in a field the hub only displays cannot stop a session
// from opening.
func (i *SnapshotInfo) UnmarshalJSON(b []byte) error {
	var m map[string]json.RawMessage
	_ = json.Unmarshal(b, &m)
	str := func(k string) *string {
		var s string
		if string(m[k]) == "null" || json.Unmarshal(m[k], &s) != nil {
			return nil
		}
		return &s
	}
	*i = SnapshotInfo{Title: str("title"), Model: str("model"), Provider: str("provider"), CWD: str("cwd"),
		ReasoningEffort: str("reasoning_effort"), Vision: Vision(b)}
	var n float64
	if json.Unmarshal(m["context_length"], &n) == nil {
		v := int64(n)
		i.ContextLength = &v
	}
	if u := m["usage"]; len(u) > 0 && u[0] == '{' {
		i.Usage = u
	}
	return nil
}

// Admission statuses in a snapshot's pending list.
// A started row is the running turn's own input, or one Hermes hands to
// that turn as a steer (gateway/session_queued_controls.py pending_rows).
const (
	AdmissionQueued  = "queued"
	AdmissionStarted = "started"
	AdmissionUnknown = "unknown"
)

// PendingAdmission is one input in a snapshot's pending list: queued behind
// the running turn, or "unknown" when its turn was lost in a gateway restart.
// An unknown row holds back every input queued after it until it is resolved.
type PendingAdmission struct {
	AdmissionID         string `json:"admission_id"`
	Sequence            int64  `json:"sequence"`
	Status              string `json:"status"`
	ExecutionGeneration *int64 `json:"execution_generation"`
	Text                string `json:"text"`
	InputID             string `json:"input_id,omitempty"`
	// Read is set from the moment the running turn took a steered input
	// in (Talaria Hermes publishes it with a session.info); absent from an
	// older Hermes, which says nothing until the turn ends.
	Read bool `json:"read,omitempty"`
	// Authorship is who wrote the input (Talaria Hermes agent/authorship.py),
	// absent from an older Hermes.
	Authorship json.RawMessage `json:"authorship,omitempty"`
}

// Producer is the producer that queued an input when Hermes queued it
// itself, such as "cron" for a cron result, else "". Hermes names such an
// input by a JSON array whose first element is the producer
// (gateway/session_automation.py admit_route_wake); a user's input has the
// submission ID of the client.
func Producer(inputID string) string {
	if !strings.HasPrefix(inputID, "[") {
		return ""
	}
	var parts []any
	if json.Unmarshal([]byte(inputID), &parts) != nil || len(parts) == 0 {
		return ""
	}
	p, _ := parts[0].(string)
	return p
}

// InfoEvent is the session.info event type. Its payload carries the pending
// list; message.start names the admission it started but not its text.
const InfoEvent = "session.info"

// InfoPayload is the part of a session.info payload the hub reads. The
// pending list and revision come in their own session.info frames
// (gateway/session_authority.py _publish_pending); the session's settings
// come in others.
type InfoPayload struct {
	Pending  []PendingAdmission `json:"pending"`
	Revision *int64             `json:"revision"`
}

// MutateParams is session.mutate's params. ExpectedGeneration is required
// for delete, model and reasoning, and refused as null by none.
type MutateParams struct {
	SessionID          string `json:"session_id"`
	RequestID          string `json:"request_id"`
	ExpectedRevision   int64  `json:"expected_revision"`
	Operation          string `json:"operation"`
	Payload            any    `json:"payload"`
	ExpectedGeneration *int64 `json:"expected_generation,omitempty"`
}

// StatusConfirmationRequired is the Status of a model pick that waits for a
// confirmation.
const StatusConfirmationRequired = "confirmation_required"

// MutateResult is the part of a session.mutate result the hub reads.
// Status is set only by a model pick that did not commit: "deferred" while
// a turn runs, "confirmation_required", or "noop".
type MutateResult struct {
	Revision            *int64 `json:"revision"`
	ExecutionGeneration *int64 `json:"execution_generation"`
	Status              string `json:"status"`
	Confirm             string `json:"confirm"`
	ConfirmMessage      string `json:"confirm_message"`
}

// Fences is the fresh revision and generation a revision_conflict or
// stale_generation refusal carries in its data.
type Fences struct {
	Revision            *int64 `json:"revision"`
	ExecutionGeneration *int64 `json:"execution_generation"`
}

// ModelPayload is session.mutate's payload for the model operation.
type ModelPayload struct {
	Model    string `json:"model"`
	Provider string `json:"provider,omitempty"`
	Confirm  string `json:"confirm,omitempty"`
}

// ModelOptionsParams is model.options's params.
type ModelOptionsParams struct {
	SessionID string `json:"session_id"`
	// Refresh asks for fresh model lists instead of the hour-long cache.
	Refresh bool `json:"refresh,omitempty"`
}

// ModelCapabilities is one model's capabilities in a model.options row.
type ModelCapabilities struct {
	Reasoning           bool  `json:"reasoning"`
	CanDisableReasoning *bool `json:"can_disable_reasoning"`
}

// ModelProvider is one provider row of model.options.
type ModelProvider struct {
	Slug              string                       `json:"slug"`
	Name              string                       `json:"name"`
	Models            []string                     `json:"models"`
	Authenticated     *bool                        `json:"authenticated"`
	UnavailableModels []string                     `json:"unavailable_models"`
	Capabilities      map[string]ModelCapabilities `json:"capabilities"`
}

// ModelOptionsResult is model.options's result.
type ModelOptionsResult struct {
	Providers []ModelProvider `json:"providers"`
	Model     string          `json:"model"`
	Provider  string          `json:"provider"`
}

// ConfigGetParams is config.get's params.
type ConfigGetParams struct {
	SessionID string `json:"session_id"`
	Key       string `json:"key"`
}

// KeyYolo is the config.get key of a session's approval bypass
// (gateway/session_busy_controls.py yolo_config): "1" when its commands
// run without approvals.
const KeyYolo = "yolo"

// ReasoningKey is the config.set key for a session's reasoning effort
// (gateway/session_tui_config.py _set_command_setting). It runs the fenced
// mutation itself and holds the change while a turn runs.
const ReasoningKey = "reasoning"

// ReasoningReset is the reasoning value that returns a session to the
// profile's default effort.
const ReasoningReset = "reset"

// AdmissionParams is prompt.cancel's params.
type AdmissionParams struct {
	SessionID   string `json:"session_id"`
	AdmissionID string `json:"admission_id"`
}

// ResolveLostParams is prompt.resolve_unknown's params.
type ResolveLostParams struct {
	SessionID           string `json:"session_id"`
	AdmissionID         string `json:"admission_id"`
	ExecutionGeneration int64  `json:"execution_generation"`
}

// Snapshot is the result of session.resume and session.create.
type Snapshot struct {
	SessionID           string             `json:"session_id"`
	Messages            []json.RawMessage  `json:"messages"`
	Running             bool               `json:"running"`
	ReplayEpoch         string             `json:"replay_epoch"`
	LastSequence        int64              `json:"last_sequence"`
	SubscriptionID      string             `json:"subscription_id"`
	ExecutionGeneration int64              `json:"execution_generation"`
	Prompts             []Prompt           `json:"prompts"`
	Pending             []PendingAdmission `json:"pending"`
	Info                SnapshotInfo       `json:"info"`
	Revision            int64              `json:"revision"`
	// InflightReply is the running reply's text so far, in its current
	// segment, and the sequence it is current as of; nil when no reply text
	// streams, or from a Hermes without Talaria Hermes patch 0057.
	InflightReply *InflightReply `json:"inflight_reply,omitempty"`
	// InflightTurn is the running turn's events so far (deltas joined) and
	// the sequence they are current as of; nil when no turn runs, or from a
	// Hermes without Talaria Hermes patch 0063.
	InflightTurn *InflightTurn `json:"inflight_turn,omitempty"`
}

// InflightTurn is a running turn's events up to Sequence, as
// session.events.since returns events: the frames after Sequence carry the
// rest of it.
type InflightTurn struct {
	Events   []Event `json:"events"`
	Sequence int64   `json:"sequence"`
}

// InflightReply is a running reply's text up to Sequence: the frames after
// Sequence carry the rest of it.
type InflightReply struct {
	Text     string `json:"text"`
	Sequence int64  `json:"sequence"`
}

// DetachParams is session.detach's params.
type DetachParams struct {
	SessionID      string `json:"session_id"`
	SubscriptionID string `json:"subscription_id"`
}

// EventsSinceParams is session.events.since's params.
type EventsSinceParams struct {
	SessionID    string `json:"session_id"`
	LastSequence int64  `json:"last_sequence"`
	ReplayEpoch  string `json:"replay_epoch,omitempty"`
}

// EventsSinceResult is session.events.since's result.
type EventsSinceResult struct {
	Events           []Event `json:"events"`
	LastSequence     int64   `json:"last_sequence"`
	ReplayEpoch      string  `json:"replay_epoch"`
	SnapshotRequired bool    `json:"snapshot_required"`
}

// SubmitParams is the subset of prompt.submit's params the hub sends.
// Hermes keys an admission by principal, session and SubmissionID
// (hermes_state_runtime.py admit_session_input): a retry under the same
// SubmissionID and text answers the admission it already holds, also
// after a gateway restart, so the hub can resend a prompt whose answer it
// lost without running it twice.
type SubmitParams struct {
	SessionID    string       `json:"session_id"`
	Text         string       `json:"text"`
	SubmissionID string       `json:"submission_id"`
	Attachments  []Attachment `json:"attachments,omitempty"`
	// InjectedKind marks text the person did not type (another agent's
	// message the hub delivers): Hermes stores it as its own row of this
	// kind, never as the user's (Talaria Hermes agent/authorship.py).
	InjectedKind string `json:"injected_kind,omitempty"`
	// DisplayKind "hidden" keeps the row out of the viewers' bubbles: the
	// model reads the text, a viewer shows the command that started it.
	DisplayKind string `json:"display_kind,omitempty"`
}

// Attachment is one image a prompt.submit carries: a path that
// image.attach_bytes staged in the profile's cache/images, and its type
// (gateway/session_ingress_media.py admit_attachments).
type Attachment struct {
	Path string `json:"path"`
	MIME string `json:"mime"`
}

// AttachBytesParams is image.attach_bytes's params. Filename only hints
// the extension; the gateway names the staged file itself
// (gateway/session_images.py).
type AttachBytesParams struct {
	SessionID     string `json:"session_id"`
	ContentBase64 string `json:"content_base64"`
	Filename      string `json:"filename,omitempty"`
}

// AttachBytesResult is the part of image.attach_bytes's result the hub
// reads.
type AttachBytesResult struct {
	Path string `json:"path"`
	MIME string `json:"mime"`
}

// FileAttachParams is file.attach's params for bytes the gateway cannot
// read from a path: it stages them in the profile's attachments folder
// (gateway/session_ancillary.py attach_file).
type FileAttachParams struct {
	SessionID string `json:"session_id"`
	DataURL   string `json:"data_url"`
	Name      string `json:"name"`
}

// FileAttachResult is the part of file.attach's result the hub reads.
type FileAttachResult struct {
	Path string `json:"path"`
	Name string `json:"name"`
}

// VisionTool is the tool that loads an image for the model. Hermes
// registers it only when the main model can see images or an auxiliary
// vision model is set (tools/vision_tools.py check_vision_requirements),
// so a session whose tools lack it cannot read attached images.
const VisionTool = "vision_analyze"

// Vision reads a session.info or snapshot info payload's tools, grouped by
// toolset (tui_gateway/server.py _session_info). It is nil when the
// payload lists no tools, as for a session whose agent is not loaded yet.
func Vision(info json.RawMessage) *bool {
	var p struct {
		Tools map[string][]string `json:"tools"`
	}
	if json.Unmarshal(info, &p) != nil || len(p.Tools) == 0 {
		return nil
	}
	found := false
	for _, names := range p.Tools {
		for _, n := range names {
			found = found || n == VisionTool
		}
	}
	return &found
}

// InterruptParams is session.interrupt's params.
type InterruptParams struct {
	SessionID           string `json:"session_id"`
	ExecutionGeneration int64  `json:"execution_generation"`
}

// StopResult is session.interrupt's result: the session's execution
// handle, and every input the stop took back (steers the turn had not read
// and queued messages). An older Hermes sends none.
type StopResult struct {
	Withdrawn []WithdrawnInput `json:"withdrawn_inputs"`
}

// WithdrawnInput is one input a Stop took back (gateway/session_authority.py
// interrupt_withdrawing). Kind is "steer" or "queued".
type WithdrawnInput struct {
	Kind         string `json:"kind"`
	AdmissionID  string `json:"admission_id"`
	SubmissionID string `json:"submission_id"`
	Text         string `json:"text"`
}

// ApprovalParams is approval.respond's params. The gateway refuses any
// other key.
type ApprovalParams struct {
	SessionID           string `json:"session_id"`
	ExecutionGeneration int64  `json:"execution_generation"`
	PromptID            string `json:"prompt_id"`
	Choice              string `json:"choice"`
}

// ClarifyParams is clarify.respond's params. An empty Answer skips the
// question; a multi-select answer is a JSON array of choice labels
// (tools/clarify_tool.py _clean_answer).
type ClarifyParams struct {
	SessionID           string `json:"session_id"`
	ExecutionGeneration int64  `json:"execution_generation"`
	PromptID            string `json:"prompt_id"`
	Answer              string `json:"answer"`
	// Via names the client that answers (hub.AnsweredInHub and the like),
	// which Hermes keeps with the answer for the question's card. Only sent
	// to a Hermes that lists CapClarifyCard: an older one refuses the key.
	Via string `json:"via,omitempty"`
}

// CapClarifyCard is the runtime.describe capability of a Hermes that takes
// clarify.respond's via, and sends the question, its choices and the answer
// with clarify.settled (Talaria Hermes patch 0115).
const CapClarifyCard = "clarify-card-v1"

// ConfigSetParams is config.set's params for a session control.
type ConfigSetParams struct {
	SessionID string `json:"session_id"`
	Key       string `json:"key"`
	Value     string `json:"value"`
}
