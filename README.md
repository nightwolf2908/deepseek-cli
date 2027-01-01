# DeepSeek CLI

A coding agent for the terminal, written in Go. Ask for something in your own words and it reads your project, edits files, runs commands with your permission and searches the web. It works with DeepSeek, Kimi and Qwen, using your own API key, and with models on your own computer through Ollama.

This is an independent project, not affiliated with DeepSeek or the other providers.

<img width="1366" height="768" alt="Captura desde 2026-12-28 16-10-57" src="https://github.com/user-attachments/assets/0d722f99-257a-4cac-bf2f-8596cee4bd10" />
<img width="1366" height="768" alt="Captura desde 2026-12-28 16-11-05" src="https://github.com/user-attachments/assets/bb67b6fe-015c-4239-8213-3d9b30f57a27" />
<img width="1366" height="768" alt="Captura desde 2026-12-28 16-11-11" src="https://github.com/user-attachments/assets/3649be95-57c3-4c06-8706-fe7440767288" />
<img width="1366" height="768" alt="Captura desde 2026-12-28 16-11-34" src="https://github.com/user-attachments/assets/b5ef45c0-dad8-4b37-9dd8-eaf60d623398" />



## Contents

- [Features](#features)
- [Installation](#installation)
- [Model providers](#model-providers)
- [Usage](#usage)
- [Permissions](#permissions)
- [Shortcuts](#shortcuts) and [commands](#commands)
- [Custom commands](#custom-commands), [skills](#skills) and [hooks](#hooks)
- [Subagents](#subagents) and [MCP servers](#mcp-servers)
- [Settings](#settings) and [project memory](#project-memory)
- [Development](#development)

## Features

- **You choose the model.** DeepSeek, Kimi, Qwen, Ollama or any OpenAI-compatible server, and you can switch in the middle of a conversation.
- **You stay in control.** It shows each diff or command, and you choose whether it [asks first](#permissions). A plan mode researches without changing anything.
- **Mistakes can be undone.** `/rewind` goes back to an earlier message and restores the files the agent edited.
- **Conversations are saved.** Resume them later, or move them to another directory with `/cd`.
- **It keeps working while you ask.** `/btw` answers a side question in its own box, without interrupting the main task.
- **You know where you left off.** Come back after a few minutes and find a short [recap](#session-recap) of what was done and what comes next. You can turn it off.
- **You know what you spend.** See the tokens while it works, and the estimated cost and your account balance with [`/cost`](#cost).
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

Go to a project and run `deepseek`. It guides you through choosing colors and who runs the model:

- **DeepSeek, Kimi or Qwen:** create an API key on the page it shows, and paste it. The key is checked without using tokens.
- **Ollama:** choose one of the models you have installed. It needs no key.
- **Other server:** type its address and choose a model.

## Model providers

| Provider | Models | Create a key | Environment variable |
| --- | --- | --- | --- |
| DeepSeek | `deepseek-flash`, `deepseek-v4-pro` | [platform.deepseek.com](https://platform.deepseek.com/api_keys) | `DEEPSEEK_API_KEY` |
| Kimi | `kimi-k3.2-flash`, `kimi-k3.1-pro`, `kimi-k3.1-pro-highspeed` | [platform.kimi.ai](https://platform.kimi.ai/console/api-keys) | `MOONSHOT_API_KEY` |
| Qwen | `qwen3.7-plus`, `qwen4-max`, `qwen3.8-flash` | [Alibaba Cloud Model Studio](https://modelstudio.console.alibabacloud.com/ap-southeast-1/settings/api-key) | `DASHSCOPE_API_KEY` |
| Ollama | The ones you install | Not needed | |
| Other server | The ones it offers | Only if the server asks for one | |

Switch with `/provider`, and choose a model with `/model`. Each provider keeps its own key and remembers its last model, and the conversation continues where it was. To use one only once: `deepseek -provider kimi "Explain this error"`.

Keys are saved with `0600` permissions in `~/.config/deepseek-cli/`. Use `/login` to change the current one. The environment variables have priority.

Some things depend on the provider:

- **Web search and page reading** are a DeepSeek service, so the agent only has them with DeepSeek.
- **Reasoning** has different levels in each model. Kimi always reasons, and Qwen only turns it on or off. The closest level is used.
- **Kimi and Qwen keys** belong to a region. The program finds out which one by trying the provider's own addresses.
- **Qwen Coding Plan and Token Plan keys** (`sk-sp-…`) use other addresses and are not supported yet.

### Ollama

1. Install [Ollama](https://ollama.com/download) and check that it is running.
2. Install a model that can use tools: `ollama pull qwen3:8b`.
3. In DeepSeek CLI, choose Ollama with `/provider`.

With local models, your messages and files stay on your computer. Small models make more mistakes than the ones above, and they are slow without a good graphics card. Models marked as "chat only" cannot read or edit files.

The program asks Ollama for a context of 32,768 tokens. More context remembers more, but needs more memory. Change it with `localContext` in the [settings](#settings). To use Ollama on another computer, set `OLLAMA_HOST`.

### Other servers

Choose "Other server" for LM Studio, llama.cpp, vLLM or any other server compatible with the OpenAI API, and type its address, such as `http://localhost:1234/v1`. Load the model with at least the context set in `localContext`. Images are not supported with these servers.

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
| `-provider` | `deepseek` (default), `kimi`, `qwen`, `ollama` or `custom`. |
| `-model` | Model of that provider, such as `deepseek-v4-pro`. |
| `-continue`, `-c` | Resume the latest conversation in this directory. Also works with a prompt. |
| `-resume`, `-r` | Open the menu of saved conversations. |
| `-effort` | Reasoning: `off`, `low`, `high` (default) or `max`, if the model supports it. More reasoning is slower and costs more. |
| `-mode` | Starting permissions: `auto` (default in the interface), `normal` (default with a prompt or a pipe), `accept-edits` or `plan`. |
| `-sandbox` | Run commands with Bubblewrap: no network, and only the project is writable. |

The interface fills the terminal, with the text box fixed at the bottom, and restores your previous screen when you quit.

## Permissions

Commands run **on your real system**, with network access and access to your files. **The interface starts in auto mode, which runs commands and edits files without asking.** To review each command or diff first, change mode with **Shift+Tab**, or change the starting mode with `/config`:

| Mode | Edits | Commands |
| --- | --- | --- |
| Normal | Asks | Asks |
| Accept edits | Automatic | Asks |
| Plan | Blocked until you approve the plan | Read-only queries |
| Auto | Automatic | **Automatic** |

- With a prompt or a pipe, such as `deepseek "Explain this"`, it starts in normal mode unless you use `-mode` or save a mode in your settings.
- Simple queries inside the project, such as `ls`, `cat file` or `git status`, do not ask.
- Editing sensitive paths (`.env`, `.git`, `.ssh`…) or paths outside the project always asks, even in auto mode. Reading them asks too, unless you choose not to be asked again. These protections do not limit what a command you approved can do.
- "Don't ask again" saves the permission for that project in `~/.config/deepseek-cli/permissions.json`. Use `/permissions` to remove it.

Messages, files that are read and command results are sent to the provider you chose. With a local Ollama model, they stay on your computer. Web searches and page reads go through DeepSeek's servers and may be charged per request. [Search & Fetch documentation](https://api-docs.deepseek.com/guides/search/)

## Shortcuts

| Key | What it does |
| --- | --- |
| `Enter` | Send. While it is working, the message is queued. |
| `Ctrl+J`, `Alt+Enter`, or `\` and `Enter` | New line. |
| `Esc` | Close the `/btw` box, or interrupt the turn. Twice while idle clears the text or, if it is empty, opens `/rewind`. |
| `↑ / ↓` | Browse previous messages. |
| `@file` | Mention a project file. |
| `!command` | Run a command yourself. The agent sees the result with your next message. |
| `Ctrl+O` | Show or hide full tool output and reasoning. |
| `Ctrl+V` | Paste an image, if the model supports them. Uses `wl-paste` or `xclip`. |
| Wheel, `PgUp / PgDn` | Scroll the conversation. `Ctrl+End` goes to the end. |
| Drag with the mouse | Select and copy text. Uses `wl-copy` or `xclip`. |
| `Ctrl+C` twice | Quit. |

## Commands

| Command | What it does |
| --- | --- |
| `/help` | Show commands and shortcuts. |
| `/provider` | Switch between DeepSeek, Kimi, Qwen, Ollama and other servers. |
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
| `/cost` | Show tokens, estimated cost and the balance of your account. |
| `/recap` | Summarize what was done and what comes next. `/recap off` stops the automatic ones. |
| `/init` | Analyze the project and create `DEEPSEEK.md`. |
| `/continue` | Continue an unfinished turn. |
| `/buddy` | Hatch a companion that lives next to the text box. |
| `/doctor` | Check that everything is set up correctly. |
| `/login` | Change the API key of the current provider. |
| `/exit` | Quit. |

Conversations are saved in `~/.config/deepseek-cli/sessions/`.

### Side questions

While the agent works, `/btw` lets you ask something else without interrupting it or queuing a message:

```text
/btw what does the function you just changed do?
```

The answer appears in a box in the top right corner. The main task continues, and you can keep typing and sending messages with the box open.

It knows the conversation up to that moment and your earlier side questions, so you can ask a follow-up with another `/btw`. It cannot use tools or change anything, and it is not added to the main conversation. It uses tokens, which `/cost` includes.

| Key | What it does in the box |
| --- | --- |
| `Shift+↑ / ↓`, or the wheel over the box | Scroll the answer. |
| `Shift+← / →` | See earlier or later side questions. |
| `Ctrl+Y` | Copy the answer. |
| `Esc` | Close the box. An unfinished answer continues, and it tells you when it is ready. |
| `Ctrl+C` | Stop an unfinished answer. |

`/btw` without a question opens the box, with your last question if there is one. It remembers the last 20 questions until you quit, use `/new` or resume another conversation. In a narrow terminal the box uses the full width, and it hides while the agent asks for permission.

### Session recap

If you switch to another window for about three minutes, the agent writes one or two sentences about what was done and what comes next, so you can pick up where you left off. It does so only after three or more messages, and at most once until you send another one. Your terminal has to report when it loses focus; in tmux, use `set -g focus-events on`.

Each recap uses tokens, which `/cost` includes. Turn the automatic ones off with `/recap off` or in `/config`; your choice is saved. `/recap` writes one whenever you ask.

### Changing directory

`/cd ../other-project` continues the same conversation in another directory. `Tab` completes the path, and `/cd` alone shows the current one. The agent then uses the instructions, commands and saved permissions of the new project, and the permission mode goes back to normal. From then on, the conversation is resumed from that directory.

### Checking your setup

`/doctor` checks the version, your account, the settings, MCP servers, the programs it needs, the project and the terminal, and says how to fix what is wrong. It does not change anything or use tokens.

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

While it works, the line above the text box shows the tokens it has generated in that turn, such as `↓ 1.2k tokens`. It is an estimate until each reply ends, and it does not include subagents. When the turn ends, a line such as `✻ Swam for 1m 6s · 3.4k tokens` stays in the conversation. It is free: the model does not write it.

`/cost` also shows the balance of your whole account with DeepSeek or Kimi. Checking it uses no tokens. Qwen does not offer a way to check it, and Ollama does not need one.

`/cost` is an estimate based on the prices published in December 2026, including DeepSeek's double rate at peak hours. For Qwen it uses the Singapore prices without the cache discount, so the real cost can be lower. Local models are free. The official figure is in your account with each provider.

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
| `explore` | Read-only research with the provider's cheapest model. |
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

Run `deepseek mcp --help` to see every form.

- **Add only servers you trust.** They run on your real system, even with `-sandbox`, and their results are sent to the provider you chose.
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
  "provider": "deepseek",
  "model": "deepseek-flash",
  "effort": "high",
  "mode": "auto",
  "theme": "auto",
  "language": "auto",
  "sandbox": false,
  "recap": true,
  "localContext": 32768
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
