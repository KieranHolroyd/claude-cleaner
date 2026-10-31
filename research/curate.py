#!/usr/bin/env python3 -I
"""Turn the raw research JSON into curated plugin files in ../plugins.

Rules come from research/*.json with review patches applied below.
Caches are replaced wholesale by hand-checked lists: `safe_rm` means our
fast delete is fine; otherwise `clean` must be a runnable command.
Run:  python3 -I research/curate.py
"""
import json, os, glob

HERE = os.path.dirname(os.path.abspath(__file__))
OUT = os.path.join(HERE, "..", "plugins")

src = {}
for f in glob.glob(os.path.join(HERE, "*.json")):
    for p in json.load(open(f))["plugins"]:
        src[p["id"]] = p

# ---- rule patches: (plugin, path) -> dict of overrides, or None to drop ----
PATCH = {
    ("node", "vendor"): None,                          # moved to a deno plugin below
    ("js-frameworks", "out"): {"risk": "high"},
    ("python", "venv"): {"markers": [], "contains": ["pyvenv.cfg"]},
    ("python", ".venv"): {"markers": [], "contains": ["pyvenv.cfg"]},
    ("python", "env"): {"markers": [], "contains": ["pyvenv.cfg"], "risk": "medium"},
    ("python", ".ipynb_checkpoints"): None,            # lives in jupyter-ml
    ("bazel", "bazel-*"): None,                        # symlinks: deleting frees nothing
    ("android", "app/build"): None,                    # jvm `build` rule already covers it
    ("elixir", "deps"): {"risk": "medium"},            # always `mix deps.get`-able
    ("dart", ".flutter-plugins"): None,                # a file, not a dir
    ("dart", "ios/Pods"): None,                        # swift `Pods` rule covers it
    ("nix", "result"): None,                           # symlink into the store
    ("unity", "Library"): {"markers": [], "markers_all": ["Assets", "ProjectSettings"], "note": "Unity import cache; re-import can take a while"},
    ("unity", "Temp"): {"markers": [], "markers_all": ["Assets", "ProjectSettings"], "note": "Editor temp files"},
    ("unity", "Obj"): {"markers": [], "markers_all": ["Assets", "ProjectSettings"], "note": "Build intermediates"},
    ("unity", "Logs"): {"markers": [], "markers_all": ["Assets", "ProjectSettings"], "risk": "medium", "default": False, "note": "Editor logs"},
    ("jupyter-ml", "wandb"): {"risk": "high", "default": False, "note": "experiment runs (user data) unless synced to wandb.ai"},
    ("jupyter-ml", "mlruns"): {"risk": "high", "default": False, "note": "MLflow tracking store: experiment results, not a cache"},
    ("jupyter-ml", "lightning_logs"): {"risk": "high", "default": False, "note": "training logs and checkpoints"},
    ("unreal", "Binaries"): {"risk": "medium", "default": False},
    ("unreal", "Saved"): {"note": "Logs, crashes and autosaves, but can also hold SaveGames and Screenshots (user data)"},
    ("godot", ".import"): {"note": "Godot 3 import cache (Godot 4 uses .godot)"},
    ("swift", "Pods"): {"contains": ["Manifest.lock"]},
}

EXTRA_RULES = {
    "node": [
        {"path": ".eslintcache", "skip": True},
    ],
    "deno": [
        {"path": "vendor", "markers": ["deno.json", "deno.jsonc"], "risk": "high", "default": False,
         "restore": "deno install", "note": "only with \"vendor\": true in deno.json; may be committed"},
    ],
}

PLUGIN_META = {"deno": "Deno"}

# ---- caches, hand curated ----
C = lambda path, risk="low", note="", safe=True, clean="": {k: v for k, v in
    {"path": path, "safe_rm": safe, "risk": risk, "clean": clean, "note": note}.items() if v != "" or k == "safe_rm"}
CACHES = {
    "node": [
        C("~/.npm/_cacache", note="npm download cache; re-fetched on install", clean="npm cache clean --force"),
        C("~/.npm/_npx", note="npx package cache"),
        C("~/Library/Caches/Yarn", clean="yarn cache clean"),
        C("~/.yarn/berry/cache", clean="yarn cache clean --mirror"),
        C("~/Library/pnpm/store", safe=False, clean="pnpm store prune", note="content store hardlinked into node_modules; prune keeps what projects use"),
        C("~/.local/share/pnpm/store", safe=False, clean="pnpm store prune"),
        C("~/Library/Caches/pnpm", note="pnpm metadata cache"),
        C("~/.bun/install/cache", clean="bun pm cache rm"),
        C("~/.cache/node/corepack", note="corepack package-manager downloads"),
        C("~/Library/Caches/node-gyp", note="node headers; re-downloaded on native builds"),
        C("~/Library/Caches/electron", note="Electron binaries; re-downloaded on install"),
        C("~/Library/Caches/electron-builder"),
        C("~/Library/Caches/next-swc"),
        C("~/Library/Caches/typescript", note="tsserver type acquisition cache"),
        C("~/Library/Caches/ms-playwright", risk="medium", note="browser binaries; `npx playwright install` to restore"),
        C("~/.cache/puppeteer", risk="medium", note="browser binaries; re-downloaded on install"),
        C("~/.cache/prisma", note="Prisma engines"),
    ],
    "deno": [C("~/Library/Caches/deno", clean="deno clean")],
    "python": [
        C("~/Library/Caches/pip", clean="pip cache purge"),
        C("~/.cache/uv", safe=False, clean="uv cache clean", note="hardlinked into venvs; use uv to clean"),
        C("~/Library/Caches/pypoetry/cache", note="Poetry download cache"),
        C("~/Library/Caches/pypoetry/artifacts", note="Poetry build artifacts"),
        C("~/Library/Caches/pypoetry/virtualenvs", risk="medium", note="Poetry project venvs; `poetry install` recreates"),
        C("~/.cache/pre-commit", clean="pre-commit clean"),
        C("~/Library/Caches/pipenv"),
        C("~/.cache/huggingface", risk="high", note="downloaded models/datasets; large to re-download"),
        C("~/.cache/torch", risk="medium", note="torch hub / checkpoints; re-downloaded on demand"),
    ],
    "php": [C("~/Library/Caches/composer", clean="composer clear-cache"), C("~/.composer/cache")],
    "ruby": [C("~/Library/Caches/CocoaPods", note="CocoaPods spec/pod cache", clean="pod cache clean --all")],
    "rust": [
        C("~/.cargo/registry/cache", note="downloaded .crate files"),
        C("~/.cargo/registry/src", note="extracted crate sources"),
        C("~/.cargo/git/checkouts"),
        C("~/.cargo/git/db"),
    ],
    "go": [
        C("~/go/pkg/mod", note="module cache (read-only files handled)", clean="go clean -modcache"),
        C("~/Library/Caches/go-build", clean="go clean -cache"),
        C("~/Library/Caches/golangci-lint"),
        C("~/Library/Caches/gopls"),
    ],
    "cpp": [
        C("~/Library/Caches/ccache", clean="ccache --clear"),
        C("~/.ccache"),
        C("~/Library/Caches/Mozilla.sccache"),
        C("~/.cache/vcpkg/archives", note="vcpkg binary cache"),
        C("~/.conan2/p", safe=False, clean="conan cache clean *"),
    ],
    "bazel": [
        C("/private/var/tmp/_bazel_$USER", risk="medium", note="all Bazel output bases; stop Bazel servers first"),
        C("~/Library/Caches/bazel", risk="medium", note="Bazel 9+ output root"),
        C("~/Library/Caches/bazelisk", note="downloaded Bazel binaries"),
    ],
    "zig": [C("~/.cache/zig"), C("~/Library/Caches/zig")],
    "d": [C("~/.dub/packages", note="fetched dub packages")],
    "jvm": [
        C("~/.gradle/caches", risk="medium", note="stop daemons first: gradle --stop"),
        C("~/.gradle/wrapper/dists", note="Gradle distributions; re-downloaded by gradlew"),
        C("~/.gradle/daemon", note="daemon logs/registry"),
        C("~/.m2/repository", risk="high", note="artifacts from `mvn install` are lost; remote ones re-download"),
        C("~/.konan", risk="medium", note="Kotlin/Native toolchains and caches"),
    ],
    "scala": [
        C("~/Library/Caches/Coursier"),
        C("~/.ivy2/cache"),
        C("~/.sbt/boot", note="sbt launcher boot dirs"),
        C("~/.cache/bloop"),
    ],
    "swift": [
        C("~/Library/Developer/Xcode/DerivedData", note="Xcode build products and indexes"),
        C("~/Library/Developer/Xcode/iOS DeviceSupport", risk="medium", note="symbols copied from devices; re-copied on connect"),
        C("~/Library/Developer/Xcode/watchOS DeviceSupport", risk="medium"),
        C("~/Library/Developer/CoreSimulator/Caches"),
        C("~/Library/Caches/org.swift.swiftpm"),
        C("~/Library/Caches/com.apple.dt.Xcode"),
    ],
    "dotnet": [C("~/.nuget/packages", clean="dotnet nuget locals global-packages --clear")],
    "android": [C("~/.android/build-cache"), C("~/.android/cache")],
    "haskell": [
        C("~/.cabal/packages", note="downloaded tarballs; `cabal update` re-fetches the index"),
        C("~/.cabal/store", risk="medium", note="built dependencies; everything rebuilds"),
        C("~/.ghcup/cache"),
        C("~/.stack/pantry", risk="medium", note="package index and sources"),
    ],
    "elixir": [C("~/.hex/packages"), C("~/Library/Caches/elixir_make")],
    "elm": [C("~/.elm", note="package cache, re-downloaded on demand")],
    "dart": [C("~/.pub-cache", risk="medium", note="also holds globally activated packages", clean="dart pub cache clean --force")],
    "julia": [C("~/.julia/compiled", note="precompile cache; Julia recompiles")],
    "perl": [C("~/.cpanm/work", note="cpanm build dirs"), C("~/.cpanm/build.log")],
    "crystal": [C("~/Library/Caches/crystal")],
    "nix": [C("~/.cache/nix", note="eval/fetch cache (not the store)")],
    "terraform": [C("~/.terraform.d/plugin-cache", note="re-downloaded on `terraform init`")],
    "pulumi": [C("~/.pulumi/plugins", risk="medium", note="provider plugins; re-downloaded")],
    "homebrew": [C("~/Library/Caches/Homebrew", note="bottle/download cache", clean="brew cleanup -s")],
    "jetbrains": [C("~/Library/Caches/JetBrains", risk="medium", note="IDE indexes; close the IDEs first")],
}
DROP_CACHE_PATHS = {"~/.cpanm/build.log"}  # files, not dirs

GROUPS = {
    "javascript.json": ["node", "deno", "js-frameworks"],
    "python.json": ["python", "jupyter-ml"],
    "ruby-php.json": ["ruby", "php"],
    "systems.json": ["rust", "go", "cpp", "bazel", "buck", "zig", "nim", "d"],
    "jvm.json": ["jvm", "scala", "clojure", "android"],
    "apple-dotnet.json": ["swift", "dotnet"],
    "functional.json": ["haskell", "elixir", "erlang", "gleam", "ocaml", "elm", "purescript", "rescript"],
    "languages-misc.json": ["dart", "r", "julia", "lua", "perl", "crystal"],
    "infra.json": ["nix", "terraform", "pulumi", "serverless", "aws-sam", "cdk", "vagrant"],
    "games.json": ["unity", "unreal", "godot"],
    "docs-tooling.json": ["latex", "docs-generators", "general-tooling", "homebrew", "jetbrains"],
}

KEEP = ("path", "markers", "markers_all", "not_markers", "contains", "risk", "default", "restore", "note")


DROPPED = []


def build(pid):
    p = src.get(pid, {"id": pid, "name": PLUGIN_META.get(pid, pid), "rules": []})
    rules = []
    for r in p.get("rules", []) + EXTRA_RULES.get(pid, []):
        if r.get("skip"):
            continue
        key = (pid, r["path"])
        if key in PATCH:
            if PATCH[key] is None:
                continue
            r = {**r, **PATCH[key]}
        if "unverified" in r.get("note", "").lower():
            DROPPED.append(f"{pid}:{r['path']}")
            continue  # public release: ship fewer rules rather than guesses
        r = {k: r[k] for k in KEEP if k in r and r[k] not in ([], None, "")}
        if r.get("risk") != "low":
            r["default"] = False  # only low risk is ever preselected
        rules.append(r)
    caches = [c for c in CACHES.get(pid, []) if c["path"] not in DROP_CACHE_PATHS]
    name = p.get("name", pid)
    if pid == "node":
        name = "Node.js"
    if pid == "js-frameworks":
        name = "JS frameworks & bundlers"
    out = {"id": pid, "name": name, "rules": rules}
    if caches:
        out["caches"] = caches
    return out


used = set()
for fname, ids in GROUPS.items():
    plugins = [build(i) for i in ids]
    used.update(ids)
    with open(os.path.join(OUT, fname), "w") as fh:
        json.dump({"plugins": plugins}, fh, indent=2)
        fh.write("\n")
missing = set(src) - used
if missing:
    raise SystemExit(f"research plugins not placed in a group: {sorted(missing)}")
n_rules = sum(len(build(i)["rules"]) for ids in GROUPS.values() for i in ids)
n_caches = sum(len(build(i).get("caches", [])) for ids in GROUPS.values() for i in ids)
print("dropped unverified rules:", ", ".join(sorted(set(DROPPED))))
print(f"wrote {len(GROUPS)} files, {len(used)} plugins, {n_rules} rules, {n_caches} caches")
