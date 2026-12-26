---
name: meshtoad-bench
description: Interpret a synthetic radio bench report and explain which separate live steps require operator approval.
license: Apache-2.0
---

# MeshToad plus handheld bench

Start with the synthetic example in demo/closed-loop/README.md. From a matching checkout with Python 3 and an already verified bench-report on PATH, use `sh demo/closed-loop/run.sh --replay demo/closed-loop/testdata/replay`. If prerequisites are missing, explain the limitation and stop. This fixture illustrates the analysis only. It cannot establish packet delivery or actual device state.

See demo/meshtoad-gateway/README.md in the matching checkout. Observation connects to both devices. It requires permission and the explicit --observe mode. Stop at the report. Never promote observation to RF transmission or channel changes. Before any live request, show the endpoints, payload, affected slot, possible reboot, persistence and recovery plan to the operator. Leave transmission and configuration to the operator. Never publish identifiers or keys.
