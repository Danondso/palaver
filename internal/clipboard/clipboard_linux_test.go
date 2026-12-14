//go:build linux

package clipboard

import (
	"context"
	"encoding/binary"
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

// TestYdotoolTypeCmdTypesTextVerbatim runs the real ydotool against a fake
// ydotoold socket and checks the key presses it sends. ydotool 1.x used to type
// a stray "0" before every transcript (from the dropped --delay flag) and turned
// a literal "\n" into Enter.
func TestYdotoolTypeCmdTypesTextVerbatim(t *testing.T) {
	if _, err := exec.LookPath("ydotool"); err != nil {
		t.Skip("ydotool not installed")
	}

	// A short directory: unix socket paths are limited to 108 bytes.
	dir, err := os.MkdirTemp("", "ydo")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	sock := filepath.Join(dir, "s")
	conn, err := net.ListenUnixgram("unixgram", &net.UnixAddr{Name: sock, Net: "unixgram"})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cmd := ydotoolTypeCmd(ctx, `hi\n0`)
	cmd.Env = append(os.Environ(), "YDOTOOL_SOCKET="+sock)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("ydotool: %v: %s", err, out)
	}

	// Each datagram is a struct input_event: timeval (16 bytes), type, code, value.
	const evKey = 1
	var pressed []uint16
	buf := make([]byte, 64)
	for {
		if err := conn.SetReadDeadline(time.Now().Add(200 * time.Millisecond)); err != nil {
			t.Fatal(err)
		}
		n, err := conn.Read(buf)
		var ne net.Error
		if errors.As(err, &ne) && ne.Timeout() {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		if n != 24 {
			continue
		}
		typ := binary.LittleEndian.Uint16(buf[16:])
		code := binary.LittleEndian.Uint16(buf[18:])
		value := binary.LittleEndian.Uint32(buf[20:]) // 1 = key down
		if typ == evKey && value == 1 {
			pressed = append(pressed, code)
		}
	}

	// KEY_H, KEY_I, KEY_BACKSLASH, KEY_N, KEY_0
	want := []uint16{35, 23, 43, 49, 11}
	if !slices.Equal(pressed, want) {
		t.Errorf("key presses = %v, want %v", pressed, want)
	}
}

func TestIsWayland(t *testing.T) {
	// Just verify the function runs without panic
	_ = isWayland()
}

func TestIsWaylandDetection(t *testing.T) {
	orig := os.Getenv("WAYLAND_DISPLAY")
	defer os.Setenv("WAYLAND_DISPLAY", orig)

	os.Setenv("WAYLAND_DISPLAY", "wayland-0")
	if !isWayland() {
		t.Error("expected isWayland()=true when WAYLAND_DISPLAY is set")
	}

	os.Unsetenv("WAYLAND_DISPLAY")
	if isWayland() {
		t.Error("expected isWayland()=false when WAYLAND_DISPLAY is unset")
	}
}

func TestPasteTextRequiresDisplay(t *testing.T) {
	t.Log("clipboard.PasteText requires a display server for full testing")
}
