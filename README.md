# DeepSeek CLI

A coding agent for the terminal, written in Go. Ask for something in your own words and it reads your project, edits files, runs commands with your permission and searches the web. It uses your own DeepSeek API key.

This is an independent project, not affiliated with DeepSeek.

<img width="1366" height="768" alt="DeepSeek CLI running in a terminal" src="https://github.com/user-attachments/assets/22c270bc-5c49-40a3-9764-5dd74ec5a998" />

## Contents

- [Features](#features)
- [Installation](#installation)
- [Usage](#usage)
- [Permissions](#permissions)
- [Shortcuts](#shortcuts) and [commands](#commands)
- [Custom commands](#custom-commands), [skills](#skills) and [hooks](#hooks)
- [Subagents](#subagents) and [MCP servers](#mcp-servers)
- [Settings](#settings) and [project memory](#project-memory)
- [Development](#development)

## Features

- **You stay in control.** It shows each diff or command and asks first. A plan mode researches without changing anything.
- **Mistakes can be undone.** `/rewind` goes back to an earlier message and restores the files the agent edited.
- **Conversations are saved.** Resume them later, or move them to another directory with `/cd`.
- **It keeps working while you ask.** `/btw` answers a side question without interrupting the main task.
- **You can extend it** with custom commands, skills, hooks, subagents and MCP servers.

## Installation

DeepSeek CLI runs on Linux and is installed by building it from its source code. It takes a few minutes and does not need `sudo`, except to install missing packages.

### 1. Install the requirements

| Program | Needed for |
| --- | --- |
| [Go](https://go.dev/dl/) 1.26 or later | Building the program |
| [Git](https://git-scm.com/) | Downloading the code and its updates |
| [ripgrep](https://github.com/BurntSushi/ripgrep) (`rg`) | Searching your projects |
| `bwrap` | Optional: running commands in a sandbox |
| `pdftotext` | Optional: reading PDF files |
| `wl-clipboard` (Wayland) or `xclip` (X11) | Optional: copying text and pasting images |

On Arch Linux:

```bash
sudo pacman -S --needed go git ripgrep bubblewrap poppler wl-clipboard
```

On Fedora:

```bash
sudo dnf install golang git ripgrep bubblewrap poppler-utils wl-clipboard
```

On Debian or Ubuntu:

```bash
sudo apt install golang-go git ripgrep bubblewrap poppler-utils wl-clipboard
```

On X11, replace `wl-clipboard` with `xclip`. Then check your Go version:

```bash
go version
```

If it is older than 1.26, which is common on Debian and Ubuntu, follow the [official Go instructions](https://go.dev/doc/install) instead of using the package.

### 2. Download the code

```bash
git clone https://github.com/nightwolf2908/deepseek-cli.git
cd deepseek-cli
```

### 3. Build it

```bash
go build -o bin/deepseek .
```

The first time, Go also downloads the libraries it uses. If it finishes without showing errors, the program is in `bin/deepseek`. You can try it before installing it:

```bash
./bin/deepseek -version
```

### 4. Install it

Copy it to `~/.local/bin`, a directory for your own programs:

```bash
install -D -m 755 bin/deepseek ~/.local/bin/deepseek
```

Now you can run `deepseek` from any directory. If the terminal says that the command was not found, add `~/.local/bin` to your `PATH` with the line for your shell, and open a new terminal:

```bash
# Bash
echo 'export PATH="$HOME/.local/bin:$PATH"' >> ~/.bashrc

# Zsh
echo 'export PATH="$HOME/.local/bin:$PATH"' >> ~/.zshrc

# Fish
fish_add_path ~/.local/bin
```

To check that everything is ready, run:

```bash
deepseek doctor
```

Before the first run, it is normal for it to say that there is no API key.

### Updating

From the `deepseek-cli` directory, download the changes, then build and install again:

```bash
git pull
go build -o bin/deepseek .
install -D -m 755 bin/deepseek ~/.local/bin/deepseek
```

Your key, preferences and conversations are kept.

### Uninstalling

```bash
rm ~/.local/bin/deepseek
```

Your key, preferences and conversations stay in `~/.config/deepseek-cli/`. Delete that directory too if you do not want to keep them.

### First run

Go to a project and run `deepseek`. It guides you through choosing colors and connecting your account:

1. Create a key at [platform.deepseek.com/api_keys](https://platform.deepseek.com/api_keys). The program can open the page for you.
2. Paste it. It is checked with DeepSeek, without using tokens, and you are told if the account has no balance.

The key is saved with `0600` permissions in `~/.config/deepseek-cli/api-key`. Use `/login` to change it. You can also set `DEEPSEEK_API_KEY`, which has priority.

## Usage

```bash
cd my-project
deepseek                                    # open the interface
deepseek --continue                         # resume the latest conversation here
deepseek -mode plan                         # research without changing anything
deepseek "Explain what this project does"   # answer once and exit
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
| `/agents` | List the available subagents. |
| `/mcp` | Show MCP servers and their tools, and reconnect them. |
| `/new` | Start a new conversation. |
| `/cd <path>` | Move this conversation to another directory. |
| `/sessions` | Resume or delete conversations from any directory. |
| `/rewind` | Go back to an earlier message and restore the conversation, the files or both. |
| `/btw <question>` | Ask a side question while it keeps working. |
| `/compact [what to keep]` | Summarize the conversation to free context. |
| `/context` | Show how much context is in use and by what. |
| `/cost` | Show tokens and estimated cost. |
| `/init` | Analyze the project and create `DEEPSEEK.md`. |
| `/continue` | Continue an unfinished turn. |
| `/buddy` | Hatch a companion that lives next to the text box. |
| `/doctor` | Check that everything is set up correctly. |
| `/login` | Change your API key. |
| `/exit` | Quit. |

Conversations are saved in `~/.config/deepseek-cli/sessions/`.

### Side questions

While the agent works, `/btw` lets you ask something else without interrupting it or queuing a message:

```text
/btw what does the function you just changed do?
```

The answer appears in a panel above the text box and the main task continues. It knows the conversation up to that moment, but it cannot use tools or change anything, and it is not added to the conversation. Close it with `Esc`; `/btw` without a question shows the last answer again. It uses tokens, which `/cost` includes.

### Changing directory

`/cd ../other-project` continues the same conversation in another directory. `Tab` completes the path, and `/cd` alone shows the current one. The agent then uses the instructions, commands and saved permissions of the new project, and the permission mode goes back to normal. From then on, the conversation is resumed from that directory.

### Checking your setup

`/doctor` checks the version, your account, the settings, MCP servers, the programs it needs, the project and the terminal, and says how to fix what is wrong. It does not change anything or use tokens. It asks GitHub whether a newer version has been published.

If the interface does not start, run it from your terminal with `deepseek doctor`.

### Your buddy

`/buddy` hatches a small sea creature that keeps you company and sometimes comments on how things are going. Its species, rarity and character are random.

| Command | What it does |
| --- | --- |
| `/buddy` | Hatch it or show its card. |
| `/buddy pet` | Pet it. |
| `/buddy name <name>` | Rename it. |
| `/buddy off`, `/buddy on` | Hide it or bring it back. |

Its lines are built into the program: it uses no tokens and sends nothing. It is saved in `~/.config/deepseek-cli/buddy.json`.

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
name: database-migration
description: Steps to change the database schema of this project
---
1. Create the migration in `migrations/`.
2. Run it on the test database, and then run the tests.
```

Personal commands and skills take priority over project ones with the same name.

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

## Subagents

For broad research or separate pieces of work, the agent can start subagents. Each one has its own context and returns only a report, so your conversation stays short. Up to four run at the same time. They use tokens too, which `/cost` includes.

You can ask for them: "use two subagents to compare these modules". They follow your permission mode and ask you before doing anything that needs approval.

| Type | What it does |
| --- | --- |
| `explore` | Read-only research with `deepseek-flash`. |
| `general` | Any task, including edits and commands. |

Add your own in `agents/<name>.md`, in the same locations as custom commands. `tools` and `model` are optional:

```markdown
---
description: Reviews changes and looks for security problems
tools: Read, Glob, Grep, Bash
model: deepseek-v4-pro
---
You review code. Report only problems you can explain with a concrete example.
```

## MCP servers

[MCP](https://modelcontextprotocol.io) connects the agent to external tools, such as GitHub, databases or a browser. Add servers from your terminal:

```bash
# A program on your computer
deepseek mcp add playwright -- npx -y @playwright/mcp@latest

# With a variable, taken from your environment
deepseek mcp add my-server -e 'TOKEN=${MY_TOKEN}' -- my-mcp-server

# A remote server
deepseek mcp add github https://api.githubcopilot.com/mcp/ --header 'Authorization: Bearer ${GITHUB_TOKEN}'

deepseek mcp list
deepseek mcp remove playwright
```

- **Add only servers you trust.** They run on your real system, even with `-sandbox`, and their results are sent to DeepSeek.
- Each tool asks for permission, except in auto mode or after "Don't ask again". Plan mode only allows tools that the server declares as read-only, and still asks.
- Servers are saved under `mcpServers` in `~/.config/deepseek-cli/settings.json`, in the format other MCP clients use. Projects cannot add servers.
- Write `${NAME}` to read a secret from your environment instead of saving it in the file.
- Remote servers use streamable HTTP. Signing in through the browser (OAuth) is not supported yet: use a token in a header.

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

Run the checks before proposing a change:

```bash
gofmt -l .
go vet ./...
go test -race ./...
```

`gofmt` prints nothing when the format is correct. The tests use a simulated server: they need neither an API key nor balance. `go test -race` needs a C compiler, such as `gcc`.

## License

[MIT](LICENSE)
