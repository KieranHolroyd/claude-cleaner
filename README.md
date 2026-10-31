# claude-cleaner

**Reclaim gigabytes from AI coding agents and dependency folders on macOS. It's fast, and it's careful about what it deletes.**

Agents like Claude Code, Codex, Cursor and Conductor create a git worktree per task. Each one holds its own `node_modules`, `target` or `.venv`, and they pile up. `claude-cleaner` finds them, plus build output from 50 language ecosystems and global package caches. It shows exactly what it will delete, lets you pick quickly, and deletes only after two confirmations.

```
claude-cleaner  15 items · 67 MB found · scan 4ms · checks 33ms
selected: 9 items · 47 MB   sort: size

[~] ▾ Worktrees › Claude Code 4 items · 18 MB · 3 selected (12 MB)
  [ ] ~/Projects/acme-web › claude/refactor…    3mo    6.2 MB  1 change
  [x] ~/Projects/acme-web › claude/add-dark…    3mo    6.2 MB  clean
  [x] ~/Projects/acme-web › claude/fix-logi…    3mo    6.2 MB  clean
  [x] ~/Projects/acme-web › claude/old-spike    3mo       0 B  stale registration
[x] ▾ Worktrees › Codex 1 items · 12 kB · 1 selected (12 kB)
  [x] …ojects/billing-api › detached @ 7dbc…    3mo     12 kB  clean
[x] ▾ Dependencies & build output › Node.js 5 items · 23 MB · 5 selected (23 MB)
  [x] ~/Projects/acme-web › node_modules        3mo    8.2 MB
  [x] ~/Projects/billing-api › node_modules     3mo    8.2 MB
  [~] …orktrees/add-dark-mode › node_modules    3mo    6.1 MB  removed with its worktree
  [x] …orktrees/refactor-auth › node_modules    3mo    6.1 MB
[x] ▾ Dependencies & build output › Rust 1 items · 12 MB · 1 selected (12 MB)
  [x] ~/Projects/ferris › target                3mo     12 MB
[~] ▾ Dependencies & build output › Python 2 items · 6.6 MB · 1 selected (82 kB)
  [ ] ~/Projects/ml-notebook › .venv            3mo    6.6 MB  medium risk
  [x] …rojects/ml-notebook/pkg › __pycache__    3mo     82 kB
[ ] ▾ Global caches › Node.js 1 items · 9.8 MB · 0 selected (0 B)
  [ ] ~/.npm/_cacache                           3mo    9.8 MB  cache

space toggle  enter expand  a/n/i all/none/invert  s suggested  / filter  o sort  d delete  q quit
```

## Install

```sh
curl -fsSL https://raw.githubusercontent.com/KieranHolroyd/claude-cleaner/main/install.sh | sh
```

The script downloads the latest universal binary (Apple Silicon and Intel), checks its SHA-256, and installs it to `/usr/local/bin`, or to `~/.local/bin` if that isn't writable. Set `BIN_DIR=` to choose another location.

<details><summary>Other ways to install</summary>

- **Download a binary** from [Releases](https://github.com/KieranHolroyd/claude-cleaner/releases), extract it and put it on your PATH. If you downloaded it with a browser, macOS may quarantine it; run `xattr -d com.apple.quarantine claude-cleaner` to clear that.
- **With Go** (needs Xcode Command Line Tools for cgo): `go install github.com/KieranHolroyd/claude-cleaner@latest`
- **From source:** `git clone https://github.com/KieranHolroyd/claude-cleaner && cd claude-cleaner && go build`

</details>

macOS only. It uses macOS-specific system calls (`getattrlistbulk`, libproc) for speed.

## Usage

```sh
claude-cleaner                     # interactive: review, pick, confirm twice
claude-cleaner --dry-run           # same flow, deletes nothing
claude-cleaner --list              # print findings and suggestions, then exit
claude-cleaner --json              # same, as JSON
claude-cleaner --only worktrees    # or: artifacts, caches (comma separated)
claude-cleaner --root ~/work       # scan specific dirs instead of the defaults
```

| Key | Action |
|---|---|
| `space` | toggle an item, or a whole group on its header |
| `enter` / `→` `←` | expand / collapse a group |
| `a` `n` `i` | select all / none / invert (respects the filter) |
| `s` | reset to the suggested selection · `S` select the whole section |
| `/` | filter by path, app, branch or language |
| `o` | sort by size, age or path · `e` expand or collapse all |
| `d` | delete: shows a summary with every warning, then you press `y` and type `DELETE` |

Default scan roots are `~/Github`, `~/code`, `~/Projects`, `~/dev`, `~/Developer`, `~/src`, `~/repos`, `~/workspace` and similar (whichever exist), plus each AI app's worktree folder.

## What it finds

### AI agent worktrees
Claude Code (`<repo>/.claude/worktrees`), Codex, Cursor, T3 Code, Conductor, Superset, Windsurf, Claude Squad, Vibe Kanban, Crystal, Gemini, opencode, Sculptor, Zed and VS Code Copilot. It also lists any other worktree registered with a repo it scans, labelled *manual* and never preselected.

| State | Meaning | Preselected |
|---|---|---|
| clean | no uncommitted changes, idle more than 24h (`--worktree-idle`) | ✅ |
| stale registration | folder already gone; only git's bookkeeping is left | ✅ |
| N changes | uncommitted or untracked files | ❌ |
| N unpushed commits | detached HEAD with commits on no branch (lost if deleted) | ❌ |
| orphaned | git metadata missing, so changes can't be checked | ❌ |
| locked / in use | `git worktree lock`, or a running process has its working directory inside | ❌ |

Deleting a worktree removes its folder and its `.git/worktrees/<name>` entry, as `git worktree remove` would. **Branches are always kept.**

### Dependency & build output: 50 ecosystems
Node.js and frameworks (Next, Nuxt, SvelteKit, Astro, Vite, Turbo, Angular…), Deno, Python, Jupyter/ML, Ruby, PHP, Rust, Go, C/C++ (CMake, Meson, xmake, vcpkg…), Bazel, Buck, Zig, Nim, Java/Kotlin (Gradle, Maven), Scala, Clojure, Android, Swift/Xcode/CocoaPods, .NET, Haskell, Elixir, Erlang, Gleam, OCaml, Elm, PureScript, ReScript, Dart/Flutter, R, Julia, Lua, Perl, Nix, Terraform, Pulumi, Serverless, AWS SAM/CDK, Vagrant, Unity, Unreal, Godot, LaTeX, Sphinx/MkDocs/Hugo/Jekyll and more.

Run `claude-cleaner -plugins` for the full list.

### Global caches (opt-in, never preselected)
npm, pnpm, Yarn, Bun, pip, uv, Poetry, Cargo, Go, Gradle, Maven, CocoaPods, Xcode DerivedData and DeviceSupport, NuGet, Homebrew, Hugging Face, Playwright and more. Caches that a tool hardlinks into projects (pnpm, uv) are cleaned with the tool's own command, never deleted directly.

## Safety

- **Two confirmations.** First a summary with every warning, then you type `DELETE`. Pasted text is not accepted.
- **Folders containing files committed to git are never deleted.** If that check fails, the item is blocked.
- **Generic names** (`build`, `vendor`, `bin`, `out`, `dist`, `lib`…) only match next to the right project files (`target` needs `Cargo.toml` and so on). High-risk names are also blocked unless gitignored.
- **Preselection is conservative.** Only low-risk items untouched for 14 days (`--artifact-idle`) and clean, idle worktrees are preselected.
- **Atomic first step.** Each target is renamed to `.claude-cleaner-trash-*` before deletion, so apps never see a half-deleted folder. If a run is interrupted, the next scan offers to finish the job.
- **Refuses protected paths:** your home folder, `~/Library`, `~/Documents`, system folders and the like.

## Speed

On APFS (M-series, 11 cores), against a 1.4 GB, 68k-file `node_modules`:

| | claude-cleaner | standard tool |
|---|---|---|
| size | 120 ms | `du -sk`: 820 ms |
| delete | 1.8 s | `rm -rf`: 4.7 s |

How:
- `getattrlistbulk(2)` returns names, types, link counts and sizes for a whole folder in one syscall, instead of one `stat` per file.
- `unlinkat(2)` deletes relative to the open folder, with work spread across cores. Deletion is capped at one worker per core, because more is slower on APFS.
- One walk finds repos, worktrees and dependency folders together. The list appears immediately, and git checks and sizes stream in after it.
- Processes' working directories are read through libproc (about 2 ms; `lsof` takes over a second). Git checks are batched per repo and run in parallel.
- Hardlinked files (pnpm, bun, uv) count only toward what deleting actually frees.

## Custom plugins

Add JSON files to `~/.config/claude-cleaner/plugins/`. A plugin with the same `id` as a builtin replaces it.

```json
{"plugins":[{"id":"mytool","name":"My tool","rules":[
  {"path":".mycache","markers":["mytool.toml"],"risk":"low","default":true,"restore":"mytool build"},
  {"path":"vendor/bundle","markers":["Gemfile"],"risk":"medium"},
  {"path":"Library","markers_all":["Assets","ProjectSettings"],"risk":"medium"},
  {"path":".venv","contains":["pyvenv.cfg"],"risk":"medium"}
 ],"caches":[
  {"path":"~/Library/Caches/mytool","safe_rm":true},
  {"path":"~/.mytool/store","safe_rm":false,"clean":"mytool store prune"}
 ]}]}
```

- `path`: a folder name or glob, optionally nested (`vendor/bundle`).
- `markers`, `markers_all`, `not_markers`: files that must (any / all) or must not exist in the project folder. Markers containing `/` are checked on disk.
- `contains`: entries that must exist inside the matched folder.
- `risk`: `low`, `medium` or `high`. Only `low` + `default: true` is preselected.
- For caches, `safe_rm: false` runs `clean` instead of deleting, and only if that tool is installed.

The builtin plugins in `plugins/` are generated from `research/*.json` by `python3 -I research/curate.py`. Contributions that add ecosystems or fix rules are very welcome; please include a source for any new rule.

## Flags

```
-dry-run              full flow, deletes nothing
-list / -json         print findings and exit
-only LIST            worktrees,artifacts,caches
-root DIR             scan only these dirs (repeatable; replaces the defaults)
-worktree-idle 24h    -artifact-idle 14d   -depth 10   -no-git
-disable ID,ID        turn off builtin plugins     -plugins   -version
```

Environment overrides for tuning: `CLEANER_JOBS` (delete workers), `CLEANER_SCAN_JOBS`, `CLEANER_DEBUG=1` (phase timings).

## License

MIT. Not affiliated with Anthropic, OpenAI, Cursor or any other tool vendor named here.
