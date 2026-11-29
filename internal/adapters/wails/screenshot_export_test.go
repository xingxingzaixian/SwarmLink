package wails

import (
	"bytes"
	"context"
	"encoding/base64"
	"image"
	"image/png"
	"testing"

	"github.com/swarmlink/swarmlink/internal/domain/ports"
)

type memClip struct {
	n    int
	last ports.ScreenImage
}

func (m *memClip) WritePNG(_ context.Context, img ports.ScreenImage) error {
	m.n++
	m.last = img
	return nil
}

type countingDraft struct {
	n    int
	last ports.EncodedImage
}

func (c *countingDraft) AcceptDraft(_ context.Context, img ports.EncodedImage) error {
	c.n++
	c.last = img
	return nil
}

type emitHost struct {
	fakeOverlayHost
	events []string
}

func (e *emitHost) Emit(name string, _ any) { e.events = append(e.events, name) }

func pngB64RGBA(t *testing.T, w, h int) (string, []byte) {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	raw := buf.Bytes()
	return base64.StdEncoding.EncodeToString(raw), raw
}

func TestCommitClipboardWritesClipAndDoesNotEmitDraft(t *testing.T) {
	clip := &memClip{}
	host := &emitHost{}
	svc := &ScreenshotService{d: Deps{Overlay: host, Clipboard: clip}}
	svc.session = &overlaySession{mainMinimized: false}

	b64, _ := pngB64RGBA(t, 4, 4)
	if err := svc.CommitClipboard(b64, 4, 4); err != nil {
		t.Fatalf("CommitClipboard: %v", err)
	}
	if clip.n != 1 {
		t.Fatalf("clipboard writes=%d", clip.n)
	}
	for _, ev := range host.events {
		if ev == EventScreenshotReady {
			t.Fatal("must not emit screenshot:ready on clipboard commit")
		}
	}
	if svc.session != nil {
		t.Fatal("session should be cleared")
	}
}

func TestCommitDraftCallsSinkWithoutClipboard(t *testing.T) {
	clip := &memClip{}
	draft := &countingDraft{}
	host := &emitHost{}
	svc := &ScreenshotService{d: Deps{Overlay: host, Clipboard: clip, Draft: draft}}
	svc.session = &overlaySession{}

	b64, raw := pngB64RGBA(t, 4, 4)
	if err := svc.CommitDraft(b64, 4, 4); err != nil {
		t.Fatalf("CommitDraft: %v", err)
	}
	if clip.n != 0 {
		t.Fatal("draft path must not write clipboard")
	}
	if draft.n != 1 || !bytes.Equal(draft.last.Data, raw) {
		t.Fatalf("draft n=%d data mismatch", draft.n)
	}
}

func TestCommitDraftFallsBackToEmit(t *testing.T) {
	host := &emitHost{}
	svc := &ScreenshotService{d: Deps{Overlay: host}}
	svc.session = &overlaySession{}
	b64, _ := pngB64RGBA(t, 2, 2)
	if err := svc.CommitDraft(b64, 2, 2); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, ev := range host.events {
		if ev == EventScreenshotReady {
			found = true
		}
	}
	if !found {
		t.Fatal("expected screenshot:ready when DraftSink is nil")
	}
}

func TestCommitOverlayDelegatesToClipboard(t *testing.T) {
	clip := &memClip{}
	host := &emitHost{}
	svc := &ScreenshotService{d: Deps{Overlay: host, Clipboard: clip}}
	svc.session = &overlaySession{}
	b64, _ := pngB64RGBA(t, 2, 2)
	if err := svc.CommitOverlay(b64, 2, 2); err != nil {
		t.Fatal(err)
	}
	if clip.n != 1 {
		t.Fatalf("CommitOverlay should write clipboard, n=%d", clip.n)
	}
}
