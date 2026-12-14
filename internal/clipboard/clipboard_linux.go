//go:build linux

package clipboard

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"time"

	atclip "github.com/atotto/clipboard"
)

// isWayland returns true if the session is running under Wayland.
func isWayland() bool {
	return os.Getenv("WAYLAND_DISPLAY") != ""
}

// PasteText inserts text into the currently focused application.
// mode "type" uses direct typing (ydotool type / xdotool type) which works in all apps.
// mode "clipboard" uses clipboard + Ctrl+V (legacy behavior).
func PasteText(text string, delayMs int, mode string) error {
	if delayMs > 0 {
		time.Sleep(time.Duration(delayMs) * time.Millisecond)
	}

	if mode == "type" {
		if isWayland() {
			return typeWaylandDirect(text)
		}
		return typeX11Direct(text)
	}

	// clipboard mode (legacy)
	if isWayland() {
		return typeWayland(text)
	}
	return pasteX11(text)
}

// ensureYdotoold starts ydotoold in the background if it's not already running.
// Called once at init time.
func ensureYdotoold() {
	// Check if ydotoold is already running
	if err := exec.Command("pgrep", "-x", "ydotoold").Run(); err == nil {
		return // already running
	}
	if _, err := exec.LookPath("ydotoold"); err != nil {
		return // not installed
	}
	cmd := exec.Command("ydotoold")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		return
	}
	// Give it a moment to initialize
	time.Sleep(200 * time.Millisecond)
}

func typeWaylandDirect(text string) error {
	if _, err := exec.LookPath("ydotool"); err != nil {
		return fmt.Errorf("ydotool not found: %w (install with: apt install ydotool)", err)
	}
	ensureYdotoold()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	if err := ydotoolTypeCmd(ctx, text).Run(); err != nil {
		return fmt.Errorf("ydotool type: %w", err)
	}
	return nil
}

// ydotoolTypeCmd builds a ydotool command that types text verbatim. The text
// goes through stdin, not argv: ydotool 1.x expands backslash escapes in
// arguments (so a literal "\n" would press Enter) but not in files. The path
// /dev/stdin rather than "-" also works with ydotool 0.1.x. Avoid --delay: 1.x
// dropped it and then types its value ("0") before the text.
func ydotoolTypeCmd(ctx context.Context, text string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, "ydotool", "type", "--file", "/dev/stdin")
	cmd.Stdin = strings.NewReader(text)
	return cmd
}

func typeX11Direct(text string) error {
	if _, err := exec.LookPath("xdotool"); err != nil {
		return fmt.Errorf("xdotool not found: %w (install with: apt install xdotool)", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	cmd := exec.CommandContext(ctx, "xdotool", "type", "--delay", "0", "--", text)
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("xdotool type: %w", err)
	}
	return nil
}

func typeWayland(text string) error {
	// Use wl-copy to set the Wayland clipboard, then ydotool to press Ctrl+V.
	// ydotool works via /dev/uinput (kernel-level) which works on all compositors.
	if _, err := exec.LookPath("wl-copy"); err != nil {
		return fmt.Errorf("wl-copy not found: %w (install with: apt install wl-clipboard)", err)
	}
	if _, err := exec.LookPath("ydotool"); err != nil {
		return fmt.Errorf("ydotool not found: %w (install with: apt install ydotool)", err)
	}

	ensureYdotoold()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	cmd := exec.CommandContext(ctx, "wl-copy", "--", text)
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("wl-copy: %w", err)
	}
	cmd = exec.CommandContext(ctx, "ydotool", "key", "--delay", "0", "ctrl+v")
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("ydotool key ctrl+v: %w", err)
	}

	// Clear clipboard after paste (best-effort)
	time.Sleep(100 * time.Millisecond)
	exec.CommandContext(ctx, "wl-copy", "--clear").Run()

	return nil
}

func pasteX11(text string) error {
	if _, err := exec.LookPath("xdotool"); err != nil {
		return fmt.Errorf("xdotool not found: %w (install with: apt install xdotool)", err)
	}
	if err := atclip.WriteAll(text); err != nil {
		return fmt.Errorf("write to clipboard: %w", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "xdotool", "key", "ctrl+v")
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("xdotool paste: %w", err)
	}

	// Clear clipboard after paste (best-effort)
	time.Sleep(100 * time.Millisecond)
	atclip.WriteAll("")

	return nil
}
