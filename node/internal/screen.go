//go:build android

package node

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image/png"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

const maxScreenshotBytes = 10 * 1024 * 1024

var (
	keyCodePattern = regexp.MustCompile(`^KEYCODE_[A-Z0-9_]+$`)
)

func (runtime *capabilityRuntime) displayInfo(ctx context.Context) (displayInfo, error) {
	if runtime.bridge != nil {
		result, err := runtime.bridge.screen(ctx, screenParams{Action: "display"})
		if err != nil {
			return displayInfo{}, err
		}
		encoded, err := json.Marshal(result)
		if err != nil {
			return displayInfo{}, err
		}
		var display displayInfo
		if err := json.Unmarshal(encoded, &display); err != nil {
			return displayInfo{}, fmt.Errorf("decode Android bridge display: %w", err)
		}
		return display, nil
	}
	size, err := commandOutput(ctx, "wm", "size")
	if err != nil {
		return displayInfo{}, err
	}
	density, err := commandOutput(ctx, "wm", "density")
	if err != nil {
		return displayInfo{}, err
	}
	width, height := parseDisplaySize(size)
	return displayInfo{
		Width:         width,
		Height:        height,
		SizeOutput:    strings.TrimSpace(size),
		DensityOutput: strings.TrimSpace(density),
	}, nil
}

func coordinate(value *int, name string, maximum int) (int, error) {
	if value == nil || *value < 0 || (maximum > 0 && *value >= maximum) {
		return 0, fmt.Errorf("%s must be an integer inside the current display", name)
	}
	return *value, nil
}

func (runtime *capabilityRuntime) screen(ctx context.Context, params screenParams) (any, error) {
	if params.Action == "text" {
		return runtime.screenText(ctx, params)
	}
	if runtime.bridge != nil && os.Geteuid() != 0 && os.Geteuid() != 2000 {
		return runtime.bridge.screen(ctx, params)
	}
	switch params.Action {
	case "display":
		display, err := runtime.displayInfo(ctx)
		if err != nil {
			return nil, err
		}
		return map[string]any{"action": "display", "width": display.Width,
			"height": display.Height, "sizeOutput": display.SizeOutput,
			"densityOutput": display.DensityOutput}, nil
	case "screenshot":
		return runtime.screenshot(ctx)
	case "hierarchy":
		return runtime.hierarchy(ctx)
	}

	display, err := runtime.displayInfo(ctx)
	if err != nil {
		return nil, err
	}
	switch params.Action {
	case "tap":
		x, err := coordinate(params.X, "x", display.Width)
		if err != nil {
			return nil, err
		}
		y, err := coordinate(params.Y, "y", display.Height)
		if err != nil {
			return nil, err
		}
		if _, err := commandOutput(ctx, "input", "touchscreen", "tap", strconv.Itoa(x), strconv.Itoa(y)); err != nil {
			return nil, err
		}
		return map[string]any{"action": "tap", "x": x, "y": y, "accepted": true}, nil
	case "swipe":
		return runtime.swipe(ctx, params, display)
	case "key":
		keyCode, err := validatedKeyCode(params.KeyCode)
		if err != nil {
			return nil, err
		}
		if _, err := commandOutput(ctx, "input", "keyevent", keyCode); err != nil {
			return nil, err
		}
		return map[string]any{"action": "key", "keyCode": keyCode, "accepted": true}, nil
	default:
		return nil, fmt.Errorf("unsupported screen action: %s", params.Action)
	}
}

func (runtime *capabilityRuntime) screenText(ctx context.Context, params screenParams) (any, error) {
	if params.Text == "" || len(params.Text) > 4096 || strings.ContainsRune(params.Text, 0) || !utf8.ValidString(params.Text) {
		return nil, fmt.Errorf("text must contain between 1 and 4096 UTF-8 bytes without NUL")
	}
	// Android input text generates hardware key events and cannot encode
	// Unicode. It also treats literal %s as a space. Never send these strings
	// to it, even as root: use the APK's granted accessibility service.
	if (os.Geteuid() != 0 && os.Geteuid() != 2000) || requiresAccessibility(params.Text) {
		if runtime.bridge == nil {
			return nil, fmt.Errorf("Unicode or literal text input requires the Mira Android app bridge and accessibility permission")
		}
		return runtime.bridge.screen(ctx, params)
	}
	encoded := strings.ReplaceAll(params.Text, " ", "%s")
	if _, err := commandOutput(ctx, "input", "text", encoded); err != nil {
		return nil, err
	}
	return map[string]any{
		"action": "text", "characters": utf8.RuneCountInString(params.Text), "accepted": true,
	}, nil
}

func (runtime *capabilityRuntime) screenshot(ctx context.Context) (any, error) {
	// Foldables can emit a multiple-display warning on stderr even when
	// screencap succeeds. Keep the PNG stream binary-clean and derive the
	// dimensions from that frame, including rotations and display changes.
	frame, err := exec.CommandContext(ctx, "screencap", "-p").Output()
	if err != nil {
		if exit, ok := err.(*exec.ExitError); ok && len(exit.Stderr) != 0 {
			return nil, fmt.Errorf("screencap failed: %s", strings.TrimSpace(string(exit.Stderr)))
		}
		return nil, fmt.Errorf("screencap failed: %w", err)
	}
	if len(frame) > maxScreenshotBytes {
		return nil, fmt.Errorf("Android screenshot exceeds 10 MiB")
	}
	size, err := png.DecodeConfig(bytes.NewReader(frame))
	if err != nil {
		return nil, fmt.Errorf("screencap did not return a PNG image")
	}
	return map[string]any{
		"action":     "screenshot",
		"mimeType":   "image/png",
		"encoding":   "base64",
		"content":    base64.StdEncoding.EncodeToString(frame),
		"bytes":      len(frame),
		"width":      size.Width,
		"height":     size.Height,
		"capturedAt": time.Now().UTC().Format(time.RFC3339Nano),
	}, nil
}

func (runtime *capabilityRuntime) hierarchy(ctx context.Context) (any, error) {
	temporary := fmt.Sprintf("/data/local/tmp/mira-ui-%d.xml", time.Now().UnixNano())
	defer os.Remove(temporary)
	var content []byte
	var lastErr error
	for attempt := 0; attempt < 5; attempt++ {
		_ = os.Remove(temporary)
		output, err := commandOutput(ctx, "uiautomator", "dump", temporary)
		if err == nil {
			content, err = os.ReadFile(temporary)
		}
		if err == nil {
			lastErr = nil
			break
		}
		lastErr = fmt.Errorf("read UI hierarchy: %w (%s)", err, strings.TrimSpace(output))
		if attempt < 4 && !sleepContext(ctx, 250*time.Millisecond) {
			return nil, ctx.Err()
		}
	}
	if lastErr != nil {
		return nil, lastErr
	}
	if len(content) > maxFileBytes {
		return nil, fmt.Errorf("UI hierarchy exceeds 4 MiB")
	}
	return map[string]any{
		"action": "hierarchy", "format": "uiautomator-xml", "content": string(content),
	}, nil
}

func (runtime *capabilityRuntime) swipe(
	ctx context.Context,
	params screenParams,
	display displayInfo,
) (any, error) {
	startX, err := coordinate(params.StartX, "startX", display.Width)
	if err != nil {
		return nil, err
	}
	startY, err := coordinate(params.StartY, "startY", display.Height)
	if err != nil {
		return nil, err
	}
	endX, err := coordinate(params.EndX, "endX", display.Width)
	if err != nil {
		return nil, err
	}
	endY, err := coordinate(params.EndY, "endY", display.Height)
	if err != nil {
		return nil, err
	}
	duration := 300
	if params.DurationMS != nil {
		duration = *params.DurationMS
	}
	if duration < 1 || duration > 60000 {
		return nil, fmt.Errorf("durationMs must be between 1 and 60000")
	}
	arguments := []string{
		"touchscreen", "swipe", strconv.Itoa(startX), strconv.Itoa(startY),
		strconv.Itoa(endX), strconv.Itoa(endY), strconv.Itoa(duration),
	}
	if _, err := commandOutput(ctx, "input", arguments...); err != nil {
		return nil, err
	}
	return map[string]any{
		"action": "swipe", "startX": startX, "startY": startY,
		"endX": endX, "endY": endY, "durationMs": duration, "accepted": true,
	}, nil
}

func validatedKeyCode(value any) (string, error) {
	switch typed := value.(type) {
	case string:
		if !keyCodePattern.MatchString(typed) {
			return "", fmt.Errorf("keyCode must match KEYCODE_*")
		}
		return typed, nil
	case float64:
		integer := int(typed)
		if typed != float64(integer) || integer < 0 || integer > 999 {
			return "", fmt.Errorf("keyCode integer must be between 0 and 999")
		}
		return strconv.Itoa(integer), nil
	default:
		return "", fmt.Errorf("keyCode must be an Android keycode integer or KEYCODE_* name")
	}
}
