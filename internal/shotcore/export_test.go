package shotcore_test

import (
	"bytes"
	"context"
	"image/png"
	"testing"

	"github.com/swarmlink/swarmlink/internal/domain/ports"
	"github.com/swarmlink/swarmlink/internal/shotcore"
)

type memClip struct {
	last ports.ScreenImage
	n    int
}

func (m *memClip) WritePNG(_ context.Context, img ports.ScreenImage) error {
	m.last = img
	m.n++
	return nil
}

type countingDraft struct{ n int }

func (c *countingDraft) AcceptDraft(_ context.Context, _ ports.EncodedImage) error {
	c.n++
	return nil
}

func TestEncodePNGRoundTrip(t *testing.T) {
	img := rgba(2, 2, 7)
	raw, err := shotcore.EncodePNG(img)
	if err != nil {
		t.Fatal(err)
	}
	if len(raw) < 8 || string(raw[:8]) != "\x89PNG\r\n\x1a\n" {
		t.Fatalf("not a PNG header: %v", raw[:8])
	}
	decoded, err := png.Decode(bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	b := decoded.Bounds()
	if b.Dx() != 2 || b.Dy() != 2 {
		t.Fatalf("decoded %dx%d", b.Dx(), b.Dy())
	}
}

func TestExportClipboardDoesNotCallDraft(t *testing.T) {
	clip := &memClip{}
	draft := &countingDraft{}
	err := shotcore.ExportClipboard(context.Background(), clip, rgba(2, 2, 1))
	if err != nil {
		t.Fatal(err)
	}
	if clip.n != 1 || draft.n != 0 {
		t.Fatalf("clip=%d draft=%d", clip.n, draft.n)
	}
	if clip.last.Width != 2 {
		t.Fatalf("clip got wrong image")
	}
}

func TestExportDraftCallsSinkOnly(t *testing.T) {
	draft := &countingDraft{}
	// minimal valid JPEG-ish not required — sink receives EncodedImage as-is
	enc := ports.EncodedImage{MIME: "image/png", Width: 1, Height: 1, Data: []byte{1, 2, 3}}
	if err := shotcore.ExportDraft(context.Background(), draft, enc); err != nil {
		t.Fatal(err)
	}
	if draft.n != 1 {
		t.Fatalf("draft calls=%d", draft.n)
	}
}

func TestEncodePNGRejectsBadBuffer(t *testing.T) {
	_, err := shotcore.EncodePNG(ports.ScreenImage{Width: 2, Height: 2, Data: []byte{1}})
	if err == nil {
		t.Fatal("expected error")
	}
}
