---
name: operator-demo
description: Explain a synthetic bench replay or prepare an explicitly approved local container simulation without RF.
license: Apache-2.0
---

# Operator demo (sim, no RF)

Start with the synthetic example in demo/closed-loop/README.md. From a matching checkout with Python 3 and an already verified bench-report on PATH, use `sh demo/closed-loop/run.sh --replay demo/closed-loop/testdata/replay`. If prerequisites are missing, explain the limitation and stop. This fixture illustrates the analysis only. It cannot establish packet delivery or actual device state.

See demo/operator/README.md in the matching checkout. Simulation is a separate --simulate mode. Confirm the exact cached image digest, Docker context, loopback port and cleanup expectations first. Do not fetch missing tools or images, reuse an occupied port or remove an unrelated container. Stop on conflict. Report cleanup failures. No radio access is required.
