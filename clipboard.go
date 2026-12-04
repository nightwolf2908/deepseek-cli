package main

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"time"
)

const maxClipboardImage = 32 << 20

var clipboardImageTypes = []string{"image/png", "image/jpeg", "image/webp", "image/gif"}

func supportsImages(model string) bool {
	switch model {
	case "deepseek-flash", "deepseek-v4-flash", "deepseek-v4-flash-vision-exp":
		return true
	default:
		return false
	}
}

func clipboardImage(ctx context.Context) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()

	var tool string
	var list, read []string
	switch {
	case os.Getenv("WAYLAND_DISPLAY") != "" || os.Getenv("WAYLAND_SOCKET") != "":
		tool = "wl-paste"
		list = []string{"--list-types"}
		read = []string{"--no-newline", "--type"}
	case os.Getenv("DISPLAY") != "":
		tool = "xclip"
		read = []string{"-selection", "clipboard", "-out", "-target"}
		list = append(append([]string(nil), read...), "TARGETS")
	default:
		return "", errors.New("image paste requires a Wayland or X11 clipboard")
	}
	path, err := exec.LookPath(tool)
	if err != nil {
		return "", fmt.Errorf("install %s to paste clipboard images", tool)
	}
	types, err := clipboardOutput(ctx, path, list, 64<<10)
	if err != nil {
		return "", fmt.Errorf("could not read the clipboard: %w", err)
	}
	for _, mime := range clipboardImageTypes {
		for _, offered := range strings.Fields(string(types)) {
			if offered != mime {
				continue
			}
			data, err := clipboardOutput(ctx, path, append(read, mime), maxClipboardImage)
			if err != nil {
				return "", fmt.Errorf("could not read the clipboard image: %w", err)
			}
			actual := http.DetectContentType(data)
			for _, supported := range clipboardImageTypes {
				if actual == supported {
					return "data:" + actual + ";base64," + base64.StdEncoding.EncodeToString(data), nil
				}
			}
			return "", errors.New("clipboard image is not PNG, JPEG, WebP, or GIF")
		}
	}
	return "", errors.New("copy a PNG, JPEG, WebP, or GIF image first")
}

func clipboardOutput(ctx context.Context, path string, args []string, limit int64) ([]byte, error) {
	cmd := exec.CommandContext(ctx, path, args...)
	pipe, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	data, err := io.ReadAll(io.LimitReader(pipe, limit+1))
	if err != nil || int64(len(data)) > limit {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		if err != nil {
			return nil, err
		}
		return nil, errors.New("clipboard content exceeds the size limit")
	}
	if err := cmd.Wait(); err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, err
	}
	return data, nil
}
