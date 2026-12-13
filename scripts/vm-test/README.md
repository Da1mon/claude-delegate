# Install test on a clean macOS VM

Checks the one-prompt install on a Mac that has never seen delegate, Claude Code or
Herdr: a throwaway [Tart](https://tart.run) VM made from a vanilla macOS image (no
Homebrew, no Xcode tools). Needs a Mac with Apple Silicon, Homebrew (only to install
Tart), python3 and about 60 GB free for the first run.

```bash
scripts/vm-test/up.sh       # set up, install, check, wait for your sign-in, run a worker
scripts/vm-test/down.sh     # delete the VMs and the image, free the ~28 GB
```

## What `up.sh` does

1. Installs Tart with `brew install openai/tools/tart` if it is missing. Tart moved from
   the `cirruslabs/cli` tap to `openai/tools` in November 2026; Homebrew asks to trust
   that tap's `softnet` formula, and the script trusts only that one formula.
2. Pulls `ghcr.io/cirruslabs/macos-tahoe-vanilla:26.6.2` once as the local VM
   `clean-macos` (~25 GB download). Later runs reuse it.
3. Clones `delegate-test` from it (instant, copy-on-write), 4 CPUs and 8 GB, and boots it
   with a window. Logs in over SSH with the image's `admin`/`admin` and adds its own key
   from `~/.cache/delegate-vm-test/`.
4. In the VM: installs Claude Code (`claude.ai/install.sh`), Herdr Core
   (`releases.herdr.dev/core/install.sh`) and Claude Desktop (the official zip from
   `downloads.claude.ai`, checked against the sha256 in the Homebrew cask, and its code
   signature). Opens Desktop once so its config file exists, as on a real Mac. Starts the
   Herdr Core server from the VM's desktop session (a `.command` file opened in Terminal),
   not over SSH: a server started over SSH spawns workers that cannot read the login
   keychain, so Claude Code in them loses the sign-in and Code Mode.
5. Runs delegate's `install.sh --dry-run`, then `--yes`, from the `staging` branch with
   `--prerelease` (or `--channel main` for the latest stable release).
6. Checks: `delegate doctor` has no FAIL, Desktop's config has `mcpServers.delegate` and
   was backed up, Code Mode is on in `~/.claude/settings.json`, an MCP handshake with
   Desktop's bare environment lists all seven tools, and the config survives a Desktop
   restart.
7. Asks you to sign in to Claude Desktop and to Claude Code (`~/.local/bin/claude`, then
   `/login`) in the VM window, and waits for Enter. Nothing types passwords for you.
8. Checks that Desktop started the delegate server, then runs a real task through a
   worker: `start_worker` in `~/vm-test-project`, `send_task`, `wait`, `get_result`,
   `stop_worker`.

The VM stays up afterwards, so you can try delegate from Claude Desktop by hand.

Flags: `--channel staging|main`, `--version vX.Y.Z`, `--name delegate-test-2`,
`--headless` (no window, stops before sign-in), `--no-login`, `--reuse`,
`--image REF`, `--local-build` (after `install.sh`, swap in a binary built from this
checkout, to test a fix before it is released; needs Go). `scripts/vm-test/up.sh --help` lists them.

## `down.sh`

| Command | Deletes |
|---|---|
| `down.sh` | every `delegate-test*` VM, `clean-macos`, Tart's image cache, the SSH key |
| `down.sh --keep-image` | only the `delegate-test*` VMs; the next `up.sh` needs no download |
| `down.sh --remove-tart` | all of the above, then uninstalls Tart if it has nothing else |

## Handy Tart commands

```bash
tart list                          # VMs and cached images
tart run delegate-test             # boot with a window
tart ip delegate-test              # then: ssh admin@<ip>, password admin
tart stop delegate-test
```

`scripts/vm-test/mcp_probe.py` is the MCP client the checks use. It can also be pointed at
any delegate: `mcp_probe.py handshake -- ~/.local/bin/delegate`.
