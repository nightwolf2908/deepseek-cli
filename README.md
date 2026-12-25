# DeepSeek CLI

A coding agent for the terminal, written in Go. It uses your DeepSeek API key and works in the directory where you run it: it reads and edits files, runs commands with your permission and searches the web.

This is an independent project, not affiliated with DeepSeek.

<img width="1366" height="768" alt="DeepSeek CLI running in a terminal" src="https://github.com/user-attachments/assets/22c270bc-5c49-40a3-9764-5dd74ec5a998" />

## Installation

You need Linux, Go 1.26 or later, [ripgrep](https://github.com/BurntSushi/ripgrep) (`rg`) and a DeepSeek API key. Optional: Bubblewrap (`bwrap`) for `-sandbox`, and poppler (`pdftotext`) to read PDFs.

```bash
mkdir -p bin "$HOME/.local/bin"
go build -buildvcs=false -o bin/deepseek .
install -m 755 bin/deepseek "$HOME/.local/bin/deepseek"
```

If your terminal cannot find `deepseek`, add `~/.local/bin` to your `PATH`.

The first time, the program asks for your key without showing it and saves it with `0600` permissions in `~/.config/deepseek-cli/api-key`. You can also set `DEEPSEEK_API_KEY`.

## Usage

```bash
deepseek
deepseek --continue
deepseek -mode plan
deepseek -model deepseek-v4-pro "Explain this error"
cat build.log | deepseek "Summarize the errors"
```

With a prompt or a pipe, the answer goes to standard output and tool activity goes to standard error. If there is no terminal to ask for permission, actions that need it are rejected.

| Option | What it does |
| --- | --- |
| `-model` | Model: `deepseek-flash` (default) or `deepseek-v4-pro`. |
| `-continue`, `-c` | Resume the latest conversation in this directory. Also works with a prompt. |
| `-resume`, `-r` | Open the menu of saved conversations. |
| `-effort` | Reasoning: `off`, `low`, `high` (default) or `max`. More reasoning is slower and costs more. |
| `-mode` | Starting permissions: `normal`, `accept-edits`, `plan` or `auto`. |
| `-sandbox` | Run commands with Bubblewrap: no network, and only the project is writable. |

The interface fills the terminal, with the text box fixed at the bottom, and restores your previous screen when you quit.

## Permissions

Commands run **on your real system**, with network access and access to your files. Before each action you see the command or the full diff and decide. Change mode with **Shift+Tab**:

| Mode | Edits | Commands |
| --- | --- | --- |
| Normal | Asks | Asks |
| Accept edits | Automatic | Asks |
| Plan | Blocked until you approve the plan | Read-only queries |
| Auto | Automatic | **Automatic** |

- Simple queries inside the project, such as `ls`, `cat file` or `git status`, do not ask.
- Editing sensitive paths (`.env`, `.git`, `.ssh`…) or paths outside the project always asks, even in auto mode. Reading them asks too, unless you choose not to be asked again. These protections do not limit what a command you approved can do.
- "Don't ask again" saves the permission for that project in `~/.config/deepseek-cli/permissions.json`. Use `/permissions` to remove it.

Messages, files that are read and command results are sent to the DeepSeek API. Web searches and page reads go through DeepSeek's servers and may be charged per request. [Search & Fetch documentation](https://api-docs.deepseek.com/guides/search/)

## Shortcuts

| Key | What it does |
| --- | --- |
| `Enter` | Send. While it is working, the message is queued. |
| `Ctrl+J`, `Alt+Enter`, or `\` and `Enter` | New line. |
| `Esc` | Interrupt the turn. Twice while idle clears the text or, if it is empty, opens `/rewind`. |
| `↑ / ↓` | Browse previous messages. |
| `@file` | Mention a project file. |
| `!command` | Run a command yourself. The agent sees the result with your next message. |
| `Ctrl+O` | Show or hide full tool output and reasoning. |
| `Ctrl+V` | Paste an image with `deepseek-flash`. Uses `wl-paste` or `xclip`. |
| Wheel, `PgUp / PgDn` | Scroll the conversation. `Ctrl+End` goes to the end. |
| Drag with the mouse | Select and copy text. Uses `wl-copy` or `xclip`. |
| `Ctrl+C` twice | Quit. |

## Commands

| Command | What it does |
| --- | --- |
| `/help` | Show commands and shortcuts. |
| `/model` | Change the model. |
| `/effort` | Set the reasoning effort. |
| `/config` | Set the model, reasoning, mode, theme, language and sandbox. |
| `/permissions` | Show and remove this project's saved permissions. |
| `/tasks` | Show the output of background tasks and stop them. |
| `/skills` | List custom commands and skills. |
| `/hooks` | List the active hooks. |
| `/new` | Start a new conversation. |
| `/sessions` | Resume or delete conversations from any directory. |
| `/rewind` | Go back to an earlier message and restore the conversation, the files or both. |
| `/compact [what to keep]` | Summarize the conversation to free context. |
| `/context` | Show how much context is in use and by what. |
| `/cost` | Show tokens and estimated cost. |
| `/init` | Analyze the project and create `DEEPSEEK.md`. |
| `/continue` | Continue an unfinished turn. |
| `/exit` | Quit. |

Conversations are saved in `~/.config/deepseek-cli/sessions/`.

### Going back

`/rewind` restores the files the agent changed with its editing tools. **It does not undo what commands did** (`rm`, `git`, installers…), and it leaves alone files that changed later in some other way. The originals are stored with the conversation and deleted with it. It does not replace Git.

### Cost

`/cost` is an estimate based on the prices published in December 2026, including the double rate at peak hours. The official figure is in your DeepSeek account.

## Custom commands

A custom command is a prompt you use often, saved as a Markdown file. The file name is the command: `review.md` becomes `/review`.

| Location | Available in |
| --- | --- |
| `~/.config/deepseek-cli/commands/` | All your projects |
| `.deepseek/commands/` | That project |

```markdown
---
description: Explain a file
---
Explain $1 to someone new to the project. $ARGUMENTS
```

`$ARGUMENTS` is everything typed after the command, and `$1` to `$9` are its words. This repository includes [`/review`](.deepseek/commands/review.md).

## Skills

A skill holds the steps for one kind of task. The agent only sees its name and description, and loads the rest when the task matches. You can also call it as `/name`.

Create `skills/<name>/SKILL.md` in either of the locations above. The description decides when it is used, so make it specific:

```markdown
---
name: release
description: Steps to publish a new version of this project
---
1. Update the version.
2. Run the tests.
```

This repository includes [`release`](.deepseek/skills/release/SKILL.md). Personal commands and skills take priority over project ones with the same name.

## Hooks

A hook is a command that always runs at a given moment. Add hooks to `~/.config/deepseek-cli/settings.json` and restart the program. Projects cannot add hooks. [examples/settings.json](examples/settings.json) formats Go files after each edit:

```json
{
  "hooks": {
    "PostToolUse": [
      {"matcher": "Edit|Write|ApplyPatch", "files": "*.go", "command": "gofmt -w \"$DEEPSEEK_FILE\""}
    ]
  }
}
```

| Event | When it runs | Exit code 2 |
| --- | --- | --- |
| `PreToolUse` | Before a tool, and before asking for permission | Blocks the action |
| `PostToolUse` | After a tool succeeds | Sends its output to the agent |
| `Stop` | When the agent finishes a turn | No effect |

- `matcher` is a regular expression for the tool name: `Bash`, `Edit`, `Write`, `ApplyPatch`, `Read`, `WebFetch`… `files` filters by file name, and `timeout` is in seconds (60 by default).
- The command receives `DEEPSEEK_EVENT`, `DEEPSEEK_TOOL`, `DEEPSEEK_FILE` and `DEEPSEEK_COMMAND`, plus JSON with the details on standard input.
- Any other failure, including a timeout, shows a warning and does **not** block the action.
- Hooks run on your real system, even with `-sandbox`.

To keep the agent from running `git push`, for example, use this command in a `PreToolUse` hook for `Bash`. It is a reminder for the agent, not a security barrier:

```bash
case "$DEEPSEEK_COMMAND" in *"git push"*) echo "I push myself."; exit 2;; esac
```

## Background tasks

The agent can leave servers and long processes running while it keeps working. Interrupting a turn does not stop them; use `/tasks`. They all stop when you quit.

## Settings

`/config` saves your preferences in `~/.config/deepseek-cli/settings.json`. Command-line options take priority.

```json
{
  "model": "deepseek-flash",
  "effort": "high",
  "mode": "normal",
  "theme": "auto",
  "language": "auto",
  "sandbox": false
}
```

Themes: `auto`, `dark`, `light` and `colorblind`. With `"language": "auto"` the agent answers in the language you write in. Projects cannot change these settings.

## Project memory

The agent reads these instructions, from general to specific:

1. `~/.config/deepseek-cli/DEEPSEEK.md`, for all your projects.
2. `AGENTS.md` and `DEEPSEEK.md`, from the repository root down to the current directory.

## Development

```bash
go vet ./...
go test -race ./...
```

Binaries are not kept in the repository; publish them on GitHub Releases.
