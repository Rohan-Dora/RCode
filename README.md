# RCode

Lightweight, **token-saving**, **mobile-first** open-source agentic coding CLI built for **Termux (Android ARM64)** and Linux.

Zero external Go dependencies. Single native binary. Built and cross-compiled via GitHub Actions (Android NDK API 24).

## Why RCode vs Heavy Coding Agents?

| Aspect | Typical Heavy Agent (e.g. OpenCode v2) | RCode |
|---|---|---|
| Architecture | Client–server + Bun/Effect + TUI + SQLite + 12 MB model catalog | Single static binary, JSONL history |
| RAM | Hundreds of MB | ~10–20 MB |
| Tools per request | 28+ built-in plugins + MCP | 6 compact tools (~750 tokens) |
| Tool output cap | 50 KiB / 2,000 lines | 10 KiB / 250 lines + batched pruning |
| Prompt caching | Often off on custom OpenAI-compatible gateways (e.g. `velona.in`) | `cache_control` + `prompt_cache_key` + auto 400 fallback |
| Hidden LLM calls | Title generation + background compaction | **Zero** hidden calls (local titles, manual `/c`) |
| Default context | 200k window / 32k output | 64k window / 4k output + budget guard |
| Mobile UX | Wide boxes, alt-screen scroll issues, Ctrl chords | Inline scroll-native, width-adaptive, 1-tap `y`/`a`/`n` |

## Install on Termux

```bash
curl -fsSL https://raw.githubusercontent.com/Rohan-Dora/RCode/main/install.sh | bash
```

Or download `rcode-android-arm64` from [Releases](https://github.com/Rohan-Dora/RCode/releases) / Actions artifacts, `chmod +x`, and move to `$PREFIX/bin/rcode`.

## Quick Start

```bash
# Optional: export your key instead of saving in config.json
export VELONA_API_KEY="your-key"

# Interactive setup wizard (Velona / OpenRouter / OpenAI / Custom)
rcode setup

# Verify Termux DNS, TLS certs, config, and optional tools
rcode doctor

# Launch interactive mobile CLI
rcode

# Or one-shot prompt
rcode -p "explain main.go in 3 lines"
```

## Mobile-First Controls & Commands

- **Live `/` command menu** inside the rounded composer — type `/` to filter, `↑`/`↓` to move, `Tab` to complete, `Enter` to run.
- **Searchable pickers** for `/model` (searches all live models from Velona + configured models), `/resume`, and `/setup` — type straight away to fuzzy-filter, `↑`/`↓` to move, `Enter` to pick, `Esc` to go back.
- **OpenCode-style animated UI**: shimmer banner, Knight-Rider bidirectional gradient progress bar, collapsible thinking preview, framed tool cards with icons/timing/inline diffs, and 1-tap approval cards.

| Command | Alias | Action |
|---|---|---|
| `/clear` | `/cls`, `/n` | Clear screen & start a fresh chat |
| `/resume` | `/s` | Search & browse chat history (`↑`/`↓`), replays recent messages |
| `/model` | `/m` | Live-search & switch models |
| `/compact` | `/c` | Compact history manually (uses `compact_model` if set) |
| `/usage` | `/u` | Token, cache-hit %, context bar & cost breakdown |
| `/mode` | `/p` | Cycle mode: `ask` · `auto` · `plan` (read-only) |
| `/diff` | `/d` | Compact `git diff --stat` |
| `/undo` | `/r` | Undo last file edit or delete newly created file |
| `/cache` | `/k` | Cycle cache format: `auto` · `anthropic` · `alibaba` · `none` |
| `/budget` | `/b` | Set/show session token budget (`0` = unlimited) |
| `/paste` | — | Multi-line input (end with `.` on its own line) |
| `/copy` | — | Copy last reply via `termux-clipboard-set` |
| `/setup` | — | Re-run API setup wizard |
| `/help` | `/?` | Show commands |
| `/quit` | `/q` | Quit |

- Bracketed paste supported natively; end any line with `\` to add a newline (no `Shift+Enter` needed on mobile).
- `Ctrl+C` cancels the active stream or clears the current input; double `Ctrl+C` exits cleanly.

## Config (`~/.config/rcode/config.json`, `0600`)

```json
{
  "default_model": "deepseek/deepseek-chat",
  "compact_model": "",
  "mode": "ask",
  "max_steps": 15,
  "tool_max_bytes": 10240,
  "tool_max_lines": 250,
  "keep_recent_tools": 4,
  "prune_threshold_chars": 350,
  "prune_batch_size": 3,
  "session_budget_tokens": 0,
  "providers": {
    "velona": {
      "base_url": "https://velona.in/v1",
      "api_key_env": "VELONA_API_KEY",
      "cache_format": "auto",
      "send_cache_key": true,
      "include_usage": true
    }
  },
  "models": [
    {
      "id": "deepseek/deepseek-chat",
      "alias": "deepseek-chat",
      "provider": "velona",
      "context_limit": 64000,
      "max_output": 4096,
      "input_per_m": 0,
      "output_per_m": 0,
      "cache_read_per_m": 0,
      "currency": "₹"
    }
  ]
}
```

## Build via GitHub Actions

Every push to `main` (and `v*` tag) runs:
1. `go vet ./...` and `go test -race -v ./...`
2. Cross-compilation of:
   - `rcode-android-arm64` (Android NDK API 24, bionic libc for Termux)
   - `rcode-linux-arm64` (pure Go static binary)
   - `rcode-linux-amd64` (pure Go static binary)
3. SHA256 checksums + Actions artifact upload (and automatic GitHub Release on `v*` tags).

## License

MIT — see [LICENSE](LICENSE).
