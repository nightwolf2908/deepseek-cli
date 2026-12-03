package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

func (a *workspaceAgent) searchText(ctx context.Context, query string) (string, error) {
	if strings.TrimSpace(query) == "" || len(query) > 4096 || strings.ContainsAny(query, "\x00\r\n") {
		return "", errors.New("provide a non-empty single-line search string of up to 4096 bytes")
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "rg", "--no-config", "--fixed-strings", "--line-number",
		"--with-filename", "--no-heading", "--color=never", "--max-columns=300",
		"--max-columns-preview", "--max-count=25",
		"--glob=!.git", "--glob=!.env", "--glob=!.env.*", "--glob=!api-key",
		"--", query, ".")
	result, err := a.repositoryOutput(cmd)
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == 1 {
		return "No matches.", nil
	}
	if err != nil {
		return "", fmt.Errorf("repository search failed: %w: %s", err, result)
	}
	return result, nil
}

func (a *workspaceAgent) gitContext(ctx context.Context, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	// Disable hooks and external diff drivers, and keep observation read-only.
	options := []string{"--no-pager", "-c", "core.fsmonitor=false", "-c", "core.hooksPath=/dev/null"}
	cmd := exec.CommandContext(ctx, "git", append(options, args...)...)
	cmd.Env = []string{
		"PATH=" + os.Getenv("PATH"),
		"LANG=C",
		"GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_OPTIONAL_LOCKS=0",
		"GIT_TERMINAL_PROMPT=0",
		"GIT_CEILING_DIRECTORIES=" + filepath.Dir(a.root.Name()),
	}
	result, err := a.repositoryOutput(cmd)
	if err != nil {
		return "", fmt.Errorf("Git context unavailable: %w: %s", err, result)
	}
	if result == "" {
		return "No changes.", nil
	}
	return result, nil
}

func (a *workspaceAgent) repositoryOutput(cmd *exec.Cmd) (string, error) {
	cmd.Dir = a.root.Name()
	var output limitedOutput
	cmd.Stdout, cmd.Stderr = &output, &output
	err := cmd.Run()
	return output.String(), err
}
