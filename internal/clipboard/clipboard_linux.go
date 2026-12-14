//go:build linux

package clipboard

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	atclip "github.com/atotto/clipboard"

	"github.com/Danondso/palaver/internal/config"
)

// isWayland returns true if the session is running under Wayland.
func isWayland() bool {
	return os.Getenv("WAYLAND_DISPLAY") != ""
}

// PasteText inserts text into the currently focused application.
// mode "type" uses direct typing (ydotool type / xdotool type) which works in all apps.
// mode "clipboard" uses clipboard + Ctrl+V (legacy behavior).
func PasteText(text string, cfg config.PasteConfig) error {
	if cfg.DelayMs > 0 {
		time.Sleep(time.Duration(cfg.DelayMs) * time.Millisecond)
	}

	if cfg.Mode == "type" {
		keyDelayMs := max(cfg.KeyDelayMs, 0)
		if isWayland() {
			return typeWaylandDirect(text, keyDelayMs)
		}
		return typeX11Direct(text, keyDelayMs)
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

func typeWaylandDirect(text string, keyDelayMs int) error {
	if _, err := exec.LookPath("ydotool"); err != nil {
		return fmt.Errorf("ydotool not found: %w (install with: apt install ydotool)", err)
	}
	ensureYdotoold()

	ctx, cancel := context.WithTimeout(context.Background(), typingTimeout(text, keyDelayMs))
	defer cancel()

	if err := ydotoolTypeCmd(ctx, text, keyDelayMs, ydotoolHasKeyHold()).Run(); err != nil {
		return fmt.Errorf("ydotool type: %w", err)
	}
	return nil
}

// typingTimeout allows for the time typing text takes at keyDelayMs, which
// for ydotool is spent both between keys and holding each key, plus slack.
func typingTimeout(text string, keyDelayMs int) time.Duration {
	perKey := 2*time.Duration(keyDelayMs)*time.Millisecond + time.Millisecond
	return 10*time.Second + time.Duration(len(text))*perKey
}

// ydotoolHasKeyHold reports whether the installed ydotool is 1.x, which holds
// each key down for --key-hold ms (default 20) on top of --key-delay
// (default 20). ydotool 0.1.x has only --key-delay and rejects --key-hold.
var ydotoolHasKeyHold = sync.OnceValue(func() bool {
	out, _ := exec.Command("ydotool", "type", "--help").CombinedOutput()
	return strings.Contains(string(out), "--key-hold")
})

// ydotoolTypeCmd builds a ydotool command that types text verbatim, waiting
// keyDelayMs between keys and, with ydotool 1.x (hasKeyHold), holding each key
// for keyDelayMs. The text goes through stdin, not argv: ydotool 1.x expands
// backslash escapes in arguments (so a literal "\n" would press Enter) but not
// in files. The path /dev/stdin rather than "-" also works with ydotool 0.1.x.
// Avoid --delay: 1.x dropped it and then types its value ("0") before the text.
func ydotoolTypeCmd(ctx context.Context, text string, keyDelayMs int, hasKeyHold bool) *exec.Cmd {
	ms := strconv.Itoa(keyDelayMs)
	args := []string{"type", "--key-delay", ms}
	if hasKeyHold {
		args = append(args, "--key-hold", ms)
	}
	args = append(args, "--file", "/dev/stdin")
	cmd := exec.CommandContext(ctx, "ydotool", args...) //nolint:gosec // fixed program; args are flags and a number
	cmd.Stdin = strings.NewReader(text)
	return cmd
}

func typeX11Direct(text string, keyDelayMs int) error {
	if _, err := exec.LookPath("xdotool"); err != nil {
		return fmt.Errorf("xdotool not found: %w (install with: apt install xdotool)", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), typingTimeout(text, keyDelayMs))
	defer cancel()

	cmd := exec.CommandContext(ctx, "xdotool", "type", "--delay", strconv.Itoa(keyDelayMs), "--", text) //nolint:gosec // fixed program; typing the text is the intent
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
