# NephMesh

**Intent-driven desired state configuration for communications: declare the comms system you want, and keep it running even when there is no carrier.**

Cellular networks fail, and not only in rare emergencies. Wildfire seasons and earthquakes knock out cell service somewhere every year; add hurricanes, floods, and ordinary grid outages, and "no signal" is a routine condition, not a doomsday one. The radio technologies that keep working when the towers do not (LoRa mesh, license-free ISM bands, software defined radio) are configured by hand today, one device at a time. NephMesh explores managing them the way modern telecom manages 5G: as declared, version-controlled, continuously reconciled desired state, using the [Nephio](https://nephio.org) model of Kubernetes-native, intent-driven, Configuration-as-Data automation. It is the same design instinct that shaped early packet-switching research: assume the infrastructure can be lost, and build communications that route around the loss.

NephMesh provisions public channels and private group channels. A private channel's pre-shared key lives in a Kubernetes Secret. Updating the Secret rotates the key on a managed node. Coordinated fleet rotation is still in design. A non-default shared key protects message confidentiality, but any member can impersonate another sender. See the [threat model](docs/security/threat-model.md).

> **Disclaimer:** NephMesh is an independent, experimental open-source project. It is not affiliated with, endorsed by, or part of the official Nephio project, LF Networking, or The Linux Foundation. It consumes Nephio components as an ordinary third-party user, the same pattern other projects use to ship their own Nephio-ready packages.

## The idea

Declare in Git: *"edge site X shall run a mesh gateway on channel preset Y, bridge it to MQTT, prefer cellular when available, and report spectrum occupancy."* The system makes it so, keeps it so, and feeds sensed RF conditions back into the intent loop. The scope is radio systems broadly, not one product:

- **LoRa mesh** is the first driver. The shipped Meshtastic operator compares a node with its declared `MeshtasticNode` configuration, applies drift over TCP, and reads the device again after reboot. Other LoRa ecosystems could add drivers behind the same interface. [Operator runbook](docs/guides/operations.md)
- **Software defined radio** (the HackRF Pro and cheaper receivers) as a co-equal pillar, not a mesh accessory: containerized, fleet-managed spectrum sensing today, with room for a much larger SDR possibility space later. Receive-only by default.
- Later, a **lightweight 5G core** with a simulated RAN as the cellular leg of a hybrid failover fabric.

The through-line is a radio-agnostic intent model: any radio with a control surface worth reconciling can become a driver. Our research found every pairwise combination of these ideas in the wild, but not this specific intersection: desired-state KRM for a decentralized ISM mesh, commodity-SDR evidence that is not the mesh talking about itself, and an airtime quota, with the cluster optional at runtime. See the [gap analysis](docs/research/prior-art-and-lab.md) and the [landscape synthesis](docs/research/resilient-comms-landscape.md). Closest cousins: [Reticulum](https://reticulum.network) (crypto-native mesh, a candidate driver), MeshMonitor (live Meshtastic fleet UI), OpenAirInterface's Nephio packages (the catalog pattern, for 5G NFs that die with the cluster), and [INA-Infra](https://arxiv.org/html/2410.09765) (Nephio plus USRP-class SDR). Whether any of it deserves to exist is part of what the experiment is for.

The Kubernetes control plane runs at a powered site. It provisions field nodes ahead of a loss of service. Once configured, the nodes exchange messages directly. The [resilience harness](demo/resilience/) measures which parts of the system can disappear while messages still arrive.

The accurate framing of the value, and the honest limits, is "desired-state management for resilient radio fleets, with spectrum awareness and hybrid contingency," not "Meshtastic with Kubernetes." Physics caps the useful envelope at tens to low hundreds of nodes carrying low-bandwidth contingency traffic, and the audience is organized-operator resilience rather than a single hobbyist with five nodes. Where the project would grow if the core earns it, and why the core comes first, is written up as a design direction in the [doctrine](docs/design/doctrine.md); most of it is deliberately not built yet.

## Status

Pre-alpha. In [release 0.3.1](https://github.com/blisspixel/NephMesh/releases/tag/v0.3.1), a workload cluster measured delivery between two simulated radios before and after deletion of their management cluster.

```text
before forward: 8/8 delivered
before reverse: 8/8 delivered
after forward: 8/8 delivered
after reverse: 8/8 delivered
```

[Reproduce the two-cluster measurement](demo/resilience/#deleting-the-management-cluster).

In 0.3.0, stock Porch published an approved gateway package on kind. The simulator rebooted, and a separate client read back its region and cluster-local MQTT settings. [Reproduce the Porch install](docs/guides/porch-registration.md) or [install the signed operator image](docs/guides/operations.md#install).

```console
$ kubectl -n site1-mesh logs porch-readback
region=US mqtt_enabled=True site_broker=True primary_uplink=True
```

| You can run today | What it proves |
|---|---|
| [`demo/phase1`](demo/phase1/) | A simulated node deployed, configured, observed on MQTT, torn down |
| [`demo/operator`](demo/operator/) | The real reconcile loop, including a secure channel, no hardware |
| `nephmeshctl plan` / [`nephmesh-mcp`](docs/guides/agent-interface.md) | Report-only `CommunicationIntent` (renderable, not "objectives met") |
| [`demo/resilience`](demo/resilience/) | Measured control-plane independence and airtime-commons collapse on a UDP-sim mesh |
| [`demo/meshtoad-gateway`](demo/meshtoad-gateway/) | Two-radio LoRa text, channels, role. Needs owned hardware and `SENSOR_SSH` |
| [`demo/closed-loop`](demo/closed-loop/) | Offline evidence replay and a human-run radio bench with verified restoration |
| [`demo/edge-advisor`](demo/edge-advisor/) | Report-only local-model advice. The model never actuates |

**Next priority:** repeat the physical radio bench. The demo on `main` checks whether modeled airtime, the radio's reported channel utilization and the SDR peak agree after a preset change. CI exercises synthetic evidence. The hardware gate requires a fresh run and verified restoration. [Replay the example](demo/closed-loop/) · [Physical acceptance criteria](https://github.com/blisspixel/NephMesh/issues/47)

Held frozen: `CommunicationIntent` actuation, an enforceable `ChannelBudget`, a second radio driver, Phases 6 and 7. Hardware applies on the bench used `reconcile-demo` (TCP or serial), not an in-cluster `MeshtasticNode` with `connection.serial`. The deployed operator's wired transport is TCP 4403.

![NephMesh's reconcile loop driving a live meshtasticd sim to convergence](docs/media/operator-reconcile.png)

*NephMesh's real reconcile loop (the `Converge` state machine and CLI-backed device client the controller uses), run against a live `meshtasticd --sim` via `cmd/reconcile-demo`. Step 1 detects drift, applies only that change, and reboots. Step 2 re-verifies to `Ready`. Green is a converged state (`inSync` once Ready, `ready=true`, and `converged`). Yellow is drift or a pending reboot. `reachable=true` stays plain. Captured from an actual run on 2026-11-02. The node id is the one that sim generated.*

![The operator applying a config change to a physical Meshtastic T-Deck over USB and re-verifying to Ready](docs/media/operator-hardware-apply.png)

*The same loop against a physical handheld over USB serial (`reconcile-demo -serial`). The board rebooted and re-verified to `Ready`; the node id in the capture is the test fixture, not a lab device. The in-cluster operator's wired transport is TCP 4403. USB serial is a `reconcile-demo` path, not a shipped in-cluster `connection.serial`.* Contributions, questions, and skepticism are welcome.

## Start here

| Doc | What it covers |
|---|---|
| [Roadmap](docs/roadmap.md) | Phased plan in dependency order, the version path to 1.0, and how much runs with zero hardware (most of it) |
| [Design doctrine](docs/design/doctrine.md) | The design direction (mostly not built): intent as an outcome envelope, `MeshtasticNode` as a compiled artifact, airtime as a commons, and the honest boundaries. Read as a north star, not a feature list |
| [North star](docs/design/north-star.md) and [road to safe autonomy](docs/design/road-to-safe-autonomy.md) | What the project could honestly become (a runnable safety case for resilient autonomy), and the gated, evidence-first build order that gets there without over-scoping. See also [10x creative thinking](docs/design/10x-creative-thinking.md) for the first-principles framing (the surprise economy: shrink the demand, do not only ration it) |
| [Decision records](docs/adr/) | The significant, hard-to-reverse decisions and why, in Context/Decision/Consequences form |
| [FAQ](docs/faq.md) | The north star (a self-adapting multi-transport fabric), why Meshtastic first, secure private channels, power and autonomy, PACE/DIL, legality |
| [Architecture](docs/architecture.md) | Components, the radio-driver seam, planned CRDs, data flows, design principles |
| [Regulatory matrix](docs/reference/regulatory-matrix.md) | Informal per-region band, duty-cycle, power, and encryption-legality notes; verify against primary sources |
| [Nephio compatibility](docs/reference/nephio-compatibility.md) | Where the code stays Nephio-consumable and where it diverges on purpose, with a dated check of upstream API-group and library versions |
| [Plans](docs/plans/) | Implementation and design plans: the phases and the operator, plus the intent-layer frontier (CommunicationIntent and the compiler, signed autonomy and the safety kernel, rejoin as a treaty, key rotation, message authentication, contingency semantics) |
| [Research](docs/research/) | Sourced research: Nephio mechanics and codebase conventions, Meshtastic, SDR, prior art, terminology and legality, and a [resilient-comms landscape synthesis](docs/research/resilient-comms-landscape.md) (DTN, adversarial mesh, LoRa prior art, Reticulum/MeshCore) |
| [Operations runbook](docs/guides/operations.md) | Install, declare a node, observe (conditions, events, metrics), troubleshoot, and day-2 (key rotation, decommission, upgrade) |
| [Guides](docs/guides/) | How-to guides, for example registering the packages with Nephio Porch |
| [Examples](examples/) | Starting-point `MeshtasticNode` resources: a basic node and a secure-private-channel node with its Secret |
| [Code quality standards](docs/CODE-QUALITY-STANDARDS.md) | The engineering bar (race, fuzzing, govulncheck, envtest, assume-breach tests), what is enforced, and honest gaps |
| [Agent playbook](docs/agent-playbook.md) | Tool-agnostic commands and entry points for any coding agent or human |
| [Agent plugin](agent-plugin/) | Agent Plugins 1.0 wrap: `plugin.json`, stdio MCP, skills (report-only) |
| [MeshToad bench](demo/meshtoad-gateway/) | Synthetic replay by default. Opt-in two-radio LoRa bench: `meshtasticd` USB gateway plus a serial handheld |
| [Resilience harness](demo/resilience/) | Hardware-free MDR: control-plane independence and airtime-commons collapse |
| [Closed-loop PoC](demo/closed-loop/) | Hand-run three-witness: sense, actuate, verify. Not autonomy |
| [AGENTS.md](AGENTS.md) | Conventions for AI coding agents; the repo is agent-native from day one |
| [DISCLAIMER](DISCLAIMER.md) | Research-project and lawful-use terms: legality is your responsibility |
| [Threat model](docs/security/threat-model.md) | Security-first analysis with unmitigated risks named honestly |

## Cost, legality, and responsibility

Everything runs at $0 first: simulated radios, a simulated RAN, and kind/k3s on machines you already own. Real hardware (a ~$20 LoRa board, a ~$35 receive-only SDR) enters only when you want RF to be real.

This is a research project. Its SDR side is receive-only, and nothing here uses a software defined radio to transmit or to raise power. A Meshtastic mesh node transmits by design on license-free bands as its normal function, which the operator configures. Radio and encryption rules vary by country, band, and licensing, they change, and no one here claims to know the laws that apply to you. **You are solely responsible for ensuring that anything you do with this code and any radio hardware is legal where you are.** Please read the [DISCLAIMER](DISCLAIMER.md); any legality notes in the docs are informal, US-scoped, non-lawyer research, not legal advice. Security posture and known gaps: [threat model](docs/security/threat-model.md).

## License

[Apache 2.0](LICENSE)
