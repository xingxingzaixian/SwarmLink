package screencap

import (
	"context"
	"errors"
	"testing"

	"github.com/swarmlink/swarmlink/internal/domain/ports"
)

func TestListWindowsUnsupportedWrapped(t *testing.T) {
	c := New()
	_, err := c.ListWindows(context.Background())
	if !errors.Is(err, ports.ErrUnsupported) {
		t.Fatalf("err=%v want ports.ErrUnsupported", err)
	}
}

func TestCaptureWindowUnsupportedWrapped(t *testing.T) {
	c := New()
	_, err := c.CaptureWindow(context.Background(), "0")
	if !errors.Is(err, ports.ErrUnsupported) {
		t.Fatalf("err=%v want ports.ErrUnsupported", err)
	}
}
