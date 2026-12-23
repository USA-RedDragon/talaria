package gateway

import (
	"errors"
	"testing"
)

// The same answer must mean the same thing on either side of the deadline.
func TestSubmitReceipt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, result string
		ok           bool
	}{
		{"admission", `{"admission_id":"a","status":"started"}`, true},
		{"queued", `{"admission_id":"a","status":"queued"}`, true},
		{"lost-turn", `{"admission_id":"a","status":"unknown"}`, true},
		{"terminal", `{"admission_id":"a","status":"terminal"}`, true},
		{"unsupported", `{"admission_id":"a","status":"refused"}`, false},
		{"voice-control", `{"voice_stopped":true}`, true},
		{"missing", ``, false},
		{"null", `null`, false},
		{"empty", `{}`, false},
		{"blank", `{"admission_id":" ","status":"queued"}`, false},
		{"status-only", `{"status":"started"}`, false},
		{"false", `{"voice_stopped":false}`, false},
		{"wrong-type", `{"voice_stopped":"true"}`, false},
		{"mixed", `{"voice_stopped":true,"admission_id":"a"}`, false},
		{"mixed-false", `{"voice_stopped":false,"admission_id":"a","status":"started"}`, false},
		{"not-a-stop", `{"voice_stopped":true,"status":"started"}`, false},
		{"unknown", `{"ok":true}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			a := answer{result: []byte(tc.result)}
			r := Receipt{AdmissionID: "old", Status: AdmissionQueued}
			direct := decodeAnswer(MethodPromptSubmit, a, &r)
			ch := make(chan answer, 1)
			ch <- a
			p := &PendingSubmitError{ch: ch}
			ready, late := p.Poll()
			if !ready || (direct == nil) != tc.ok || (late == nil) != tc.ok {
				t.Fatalf("%s: direct=%v, ready=%v, late=%v", tc.result, direct, ready, late)
			}
			if again, _ := p.Poll(); again {
				t.Fatal("collected the same answer twice")
			}
			if tc.ok && (r.VoiceStopped != (tc.name == "voice-control") || (r.AdmissionID == "") != r.VoiceStopped) {
				t.Fatalf("decoded the wrong receipt: %+v", r)
			}
		})
	}
	refusal := &RPCError{Message: ReasonInvalidParams}
	ch := make(chan answer, 1)
	ch <- answer{err: refusal, result: []byte(`{"voice_stopped":true}`)}
	if ready, err := (&PendingSubmitError{ch: ch}).Poll(); !ready || !errors.Is(err, refusal) {
		t.Fatalf("lost refusal: %v, %v", ready, err)
	}
}
