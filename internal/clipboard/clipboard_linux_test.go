//go:build linux

package clipboard

import (
	"context"
	"encoding/binary"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// runYdotool types text with the real ydotool against a fake ydotoold socket
// and returns the codes of the keys it pressed and how long typing took.
func runYdotool(t *testing.T, text string, keyDelayMs int) ([]uint16, time.Duration) {
	t.Helper()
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

	// Read while ydotool runs: it blocks once the socket buffer is full.
	// Each datagram is a struct input_event: timeval (16 bytes), type, code, value.
	pressedCh := make(chan []uint16)
	go func() {
		const evKey = 1
		var pressed []uint16
		buf := make([]byte, 64)
		for {
			n, err := conn.Read(buf)
			if err != nil {
				pressedCh <- pressed
				return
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
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := ydotoolTypeCmd(ctx, text, keyDelayMs, ydotoolHasKeyHold())
	cmd.Env = append(os.Environ(), "YDOTOOL_SOCKET="+sock)
	start := time.Now()
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("ydotool: %v: %s", err, out)
	}
	elapsed := time.Since(start)

	// Let the last datagrams arrive, then stop the reader.
	if err := conn.SetReadDeadline(time.Now().Add(200 * time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	return <-pressedCh, elapsed
}

// TestYdotoolTypeCmdTypesTextVerbatim checks the key presses ydotool sends.
// ydotool 1.x used to type a stray "0" before every transcript (from the
// dropped --delay flag) and turned a literal "\n" into Enter.
func TestYdotoolTypeCmdTypesTextVerbatim(t *testing.T) {
	pressed, _ := runYdotool(t, `hi\n0`, 2)

	// KEY_H, KEY_I, KEY_BACKSLASH, KEY_N, KEY_0
	want := []uint16{35, 23, 43, 49, 11}
	if !slices.Equal(pressed, want) {
		t.Errorf("key presses = %v, want %v", pressed, want)
	}
}

// TestYdotoolTypeCmdHonorsKeyDelay checks that the key delay reaches ydotool.
// At ydotool 1.x's defaults (20 ms between keys plus 20 ms held) 200
// characters take 8 s; at 2 ms they take under a second.
func TestYdotoolTypeCmdHonorsKeyDelay(t *testing.T) {
	text := strings.Repeat("hi ", 67)[:200]
	pressed, elapsed := runYdotool(t, text, 2)
	if len(pressed) != len(text) {
		t.Errorf("pressed %d keys, want %d", len(pressed), len(text))
	}
	if elapsed > 3*time.Second {
		t.Errorf("typing %d characters took %v, want under 3s", len(text), elapsed)
	}
}

func TestTypingTimeoutCoversTypingTime(t *testing.T) {
	text := strings.Repeat("x", 2000)
	// Typing takes len(text) * 2 * keyDelay (delay + hold) = 16 s here.
	if got := typingTimeout(text, 4); got < 16*time.Second {
		t.Errorf("typingTimeout = %v, shorter than the 16s typing takes", got)
	}
	if got := typingTimeout("", 0); got != 10*time.Second {
		t.Errorf("typingTimeout(empty) = %v, want 10s", got)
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
