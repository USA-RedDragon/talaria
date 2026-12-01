package service_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/USA-RedDragon/talaria/hub/internal/gateway/gatewaytest"
	"github.com/USA-RedDragon/talaria/hub/internal/hub"
	"github.com/USA-RedDragon/talaria/hub/internal/service"
)

// numberedFiles acts like the device plugin: it never overwrites, so each
// upload of image.png lands in a new file (image-2.png, image-3.png...).
// failFirst makes the first call write its file and then fail, as an
// upload does when the page that sent it drops the connection.
type numberedFiles struct {
	mu        sync.Mutex
	writes    int
	failFirst bool
	cancel    context.CancelFunc
}

const imagePNG = "image.png"

func (d *numberedFiles) PutFile(ctx context.Context, _, _, _, name string, _ []byte) (string, bool, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.writes++
	p := "/home/alice/src/.hermes/attachments/" + name
	if d.writes > 1 {
		stem, ext, _ := strings.Cut(name, ".")
		p = fmt.Sprintf("/home/alice/src/.hermes/attachments/%s-%d.%s", stem, d.writes, ext)
	}
	if d.cancel != nil {
		d.cancel()
		d.cancel = nil
	}
	if d.failFirst && d.writes == 1 {
		return "", false, hub.TransientUpload(fmt.Errorf("%w: Could not reach the agent to save %s. Try again in a moment", hub.ErrAttachment, name))
	}
	if err := ctx.Err(); err != nil {
		return "", false, fmt.Errorf("%w: %w", hub.ErrAttachment, err)
	}
	return p, true, nil
}

// A page that never got the answer sends the prompt again under its id,
// with the same files. The hub must save the files once and send Hermes
// the same text, or Hermes refuses the retry as a different message under
// one id (admission_conflict) and the page drops a message that arrived.
func TestRetriedPromptWithAnImageSavesItOnce(t *testing.T) {
	t.Parallel()
	e := setup(t, service.Options{})
	files := &numberedFiles{}
	e.svc.SetFiles(files)
	ctx := hub.WithSubmissionID(context.Background(), "hub:retry-1")
	img := hub.Attachment{Name: imagePNG, Data: []byte(pngHead)}
	var first string
	for i := range 4 {
		res, err := e.svc.Prompt(ctx, userAlice, backendPC, sLive, "well that's an issue", img)
		if err != nil {
			t.Fatalf("attempt %d: %v", i+1, err)
		}
		if res.ID != "hub:retry-1" {
			t.Fatalf("attempt %d: id = %q", i+1, res.ID)
		}
		text, _ := lastSubmit(t, e.gw)
		if first == "" {
			first = text
		}
		if text != first {
			t.Fatalf("attempt %d changed the text:\n%q\n%q", i+1, text, first)
		}
	}
	if files.writes != 1 {
		t.Fatalf("the image was saved %d times, want once", files.writes)
	}
	if !strings.Contains(first, "attached a file: image.png") {
		t.Fatalf("the message lost its image note: %q", first)
	}
	s, _ := e.gw.Session(sLive)
	users := 0
	for _, m := range s.Messages {
		if t, _ := m[kText].(string); m["role"] == roleUser && strings.HasPrefix(t, "well that's an issue") {
			users++
		}
	}
	if users != 1 {
		t.Fatalf("%d user messages, want 1", users)
	}
}

// The page's connection dropping while the hub saves the image must not
// cancel the upload: the message still arrives with its note, so its
// bubble shows the image.
func TestPromptKeepsItsImageNoteWhenTheRequestIsCancelled(t *testing.T) {
	t.Parallel()
	e := setup(t, service.Options{})
	ctx, cancel := context.WithCancel(hub.WithSubmissionID(context.Background(), "hub:gone-1"))
	defer cancel()
	e.svc.SetFiles(&numberedFiles{cancel: cancel})
	if _, err := e.svc.Prompt(ctx, userAlice, backendPC, sLive, "look", hub.Attachment{Name: imagePNG, Data: []byte(pngHead)}); err != nil {
		t.Fatal(err)
	}
	text, _ := lastSubmit(t, e.gw)
	if !strings.Contains(text, "attached a file: image.png") {
		t.Fatalf("no image note: %q", text)
	}
}

// A copy that fails once is tried again before the prompt goes out, so
// the first message carries its note instead of none.
func TestImageCopyThatFailsOnceIsTriedAgain(t *testing.T) {
	t.Parallel()
	e := setup(t, service.Options{})
	files := &numberedFiles{failFirst: true}
	e.svc.SetFiles(files)
	if _, err := e.svc.Prompt(context.Background(), userAlice, backendPC, sLive, "look", hub.Attachment{Name: imagePNG, Data: []byte(pngHead)}); err != nil {
		t.Fatal(err)
	}
	text, _ := lastSubmit(t, e.gw)
	if !strings.Contains(text, "attached a file: image-2.png") {
		t.Fatalf("no image note after the retry: %q", text)
	}
}

// A copy the device refuses for good is not tried again and the prompt
// still goes out with the image for the model.
func TestImageCopyRefusedForGoodIsNotRepeated(t *testing.T) {
	t.Parallel()
	e := setup(t, service.Options{})
	files := &refusingFiles{}
	e.svc.SetFiles(files)
	if _, err := e.svc.Prompt(context.Background(), userAlice, backendPC, sLive, "look", hub.Attachment{Name: imagePNG, Data: []byte(pngHead)}); err != nil {
		t.Fatal(err)
	}
	if files.calls != 1 {
		t.Fatalf("a refused copy was tried %d times", files.calls)
	}
	if _, atts := lastSubmit(t, e.gw); len(atts) != 1 || !strings.HasPrefix(atts[0].Path, gatewaytest.StagedImages) {
		t.Fatalf("attachments = %+v", atts)
	}
}

type refusingFiles struct{ calls int }

func (r *refusingFiles) PutFile(context.Context, string, string, string, string, []byte) (string, bool, error) {
	r.calls++
	return "", false, errors.New("write refused")
}
