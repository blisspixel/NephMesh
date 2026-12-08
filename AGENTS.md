# NephMesh agent instructions

An independent experimental project applying Nephio-style intent-driven automation (Kubernetes, kpt/Porch, Configuration as Data) to radio systems generally: LoRa mesh, wider LoRa, and software defined radio. It is not affiliated with the official Nephio project or the Linux Foundation. We consume Nephio as a third party, the same pattern OpenAirInterface uses for its packages.

Scope is deliberately broader than any single radio. Meshtastic is the first concrete driver because it has the most complete programmable control surface (a documented API, scriptable config, a simulation mode), not because the project is only about Meshtastic. Software defined radio (the HackRF Pro and cheaper receivers) is a co-equal pillar, spectrum sensing today and more later, not a Meshtastic accessory. The design keeps a radio-agnostic seam so other LoRa ecosystems (LoRaWAN, other mesh firmwares) and richer SDR workloads can become additional drivers behind the same intent model. A new radio earns its way in by having a control surface worth reconciling; see `docs/faq.md`.

## Layout and seams

- `docs/agent-playbook.md` is the tool-agnostic command surface: exact commands for building, testing, rendering, and `sh hack/check-all.sh`.
- Sources of truth: `docs/roadmap.md` (phased plan in dependency order), `docs/architecture.md`, and `docs/research/`. Source, tests, manifests, and lockfiles outrank prose.
- Planned layout (`docs/plans/engineering-conventions.md`): `packages/`, `api/`, `krm-functions/`, `operators/`, `exporters/`, `demo/`, plus `distros/` only if cloud-specific material ever exists. Do not create a directory until its roadmap phase starts.
- Agent scratch directory: `.agent/` (gitignored).

<!-- agent-baseline v1. Shared across repositories. Edit the canonical copy, not this block. -->
## Working agreements

### Start tidy, stop tidy
Work here may come from several agent tools, and sessions can end partway through a task.
- **Check first.** Before new work, run `git fetch --prune`, then check `git worktree list`, local and remote branches, and open PRs. Finish, merge or park leftover work instead of starting a parallel attempt. Squash merges hide merged work from ancestry, so check PR state, not only `git branch --merged`.
- **Checkpoint and hand off.** Commit and push at meaningful checkpoints. Before stopping, leave a short handoff note in the PR or commit message saying what is done and what is next.
- **Keep the tree clean.** Fixtures, scratch scripts, logs and generated output go only in the designated test or temp locations or this repository's gitignored agent scratch directory. Remove scratch artifacts before finishing.
- **Leave no orphans.** Merge promptly, delete merged branches, and close finished PRs and issues. Remove a worktree or branch only once its work is merged or pushed, never with `--force`. Run `git worktree prune` for entries whose directories are gone.
- **Goal state.** One `main` with CI passing. Never leave `main` red or work stranded on a side branch.
- **Ask when unclear.** If it is unclear whether leftover work should be finished, kept or removed, stop and ask instead of guessing.

### Evidence over assertion
- Done means the repository's own checks pass on the exact revision and the evidence matches the claim: a test, a smoke run, a measurement. Say which commands ran and what they showed.
- The author of a change never certifies its own work. Tests you wrote or changed are judged by CI or an independent reviewer, not by your summary.
- Never weaken, skip or delete a check, test or lint rule to get green. Fix the root cause, or stop and report.

### Stay current
- Use the latest stable release of dependencies, toolchains, actions and base images. Pins and lockfiles exist for reproducibility and are bumped by automation; they are never a reason to stay on an old version.
- Never downgrade or pin back to make CI pass. A hold needs a reason, a linked upstream issue and an expiry date, and is tracked as debt.
- Fix security advisories by updating.

### Privacy, spend and CI
- Privacy first: no telemetry, analytics or phone-home code. Network calls only for the product's stated purpose.
- No paid service calls, cloud resources or new spend without the owner's explicit approval. Add a dependency only with a stated need.
- Private repositories run CI only on the self-hosted runners, with no hosted fallback. Public repositories never use self-hosted runners.
- Never cancel CI runs, and never set `cancel-in-progress: true`.

### Writing and attribution
- No AI or tool attribution anywhere: no `Co-authored-by` trailer naming a tool, model or bot, no "Generated with" lines, and no tool names as credit in commits, PRs, issues, release notes, comments or docs.
- No em dashes, en dashes or emoji in anything written to the repository or forge.
- Instruction files name no individuals. Say "the owner" or "the maintainer".
<!-- end agent-baseline v1 -->

## Verify

Run `sh hack/check-all.sh` from the repository root before committing. It runs the repo gates (`check-headers`, `check-style`, `check-manifests`, `check-transmit`, `check-actions`, `check-secrets`, `check-lab-identity`, `test-check-dco`), Go build, vet, test, coverage, and lint across `api` and `operators/meshtastic-operator`, and kpt package render checks when Docker is available.
Toolchain: Go version is pinned in `api/go.mod` and `operators/meshtastic-operator/go.mod` (see `docs/reference/nephio-compatibility.md`); do not restate the version here.

## Repository gates

- **Prose and README:** Plain, factual, humble prose ("explores", "would be"). Cite sources with links in research docs. Keep `README.md` short and link into `docs/`.
- **Code quality (`docs/CODE-QUALITY-STANDARDS.md`):** One responsibility per file (including YAML); zero TODOs, stubs, or commented-out code; comments explain constraints, not mechanics; tests-first for Go code (testify plus golden tests) with coverage >= 80 percent; prefer deterministic `hack/` gates over prose rules.
- **Safety and RF:** Receive-only by default. Transmit paths are explicit opt-in with regulatory notes in `docs/research/sdr-spectrum-sensing.md` and `docs/research/terminology-and-legality.md`. Never add transmit features casually; `hack/check-transmit.sh` enforces the transmit interlock.
- **Architecture:** Consume Nephio, never fork or vendor it. $0 first against simulated radios before hardware. Target SoapySDR (driver strings in config, not code). Minimal-diff reconciliation (Meshtastic reboots on apply). Plain KRM YAML with Kptfile pipelines (no Helm templating). Provider-neutral core (no cloud SDKs). Deployed nodes must run autonomously with the control plane gone; air-gapped and offline paths are first-class.
- **Cross-platform and upstream compatibility:** Hardware-free paths must work on Windows, macOS, and Linux via POSIX shell scripts. Follow `docs/research/nephio-codebase.md` (Apache-2.0 file headers, DCO sign-off via `git commit -s`).
- **Deepr expert council (optional host capacity):** When `deepr` MCP is connected (`.mcp.json`), consult read-only (`synthesis_backend=local`, `budget=0`) against `NephMesh Hybrid Resilient Comms`, `Meshtastic LoRa Mesh Automation`, `Commodity SDR and HackRF Spectrum Sensing`, and `Nephio Intent Network Automation`. Experts advise; agents write the code and never run as the live reconcile loop.

## External facts agents commonly get wrong

- Meshtastic node config (region, channels, MQTT) lives in protobuf prefs via TCP 4403 or the Python CLI, NOT in meshtasticd's `config.yaml`.
- MQTT JSON topics are lossy and unsupported on nRF52; protobuf `msh/REGION/2/e/...` ServiceEnvelope topics are canonical.
- HackRF One is discontinued (HackRF Pro is current); RTL-SDR Blog V4 is end of line.
- Public `mqtt.meshtastic.org` is heavily restricted; demos use a private broker.
- US-scoped research reads FCC Part 15 as permitting encryption on license-free ISM bands (the prohibition is Part 97 amateur radio). Hedge legal statements, scope to US, call it non-lawyer research, and link the DISCLAIMER.
