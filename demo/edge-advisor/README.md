# Edge AI advisor: a local model reasoning over sensed spectrum

This demo puts a language model in the sensing loop: a model reads the sensed
spectrum (occupancy plus classified emissions) and the current radio config, and
proposes a mesh action with a rationale. It runs against a local Ollama server, so
it works with no cloud, which is the point for comms that must survive a carrier
outage.

## What it is, and what it is not

It **is** an advisor. The model proposes; it never actuates. The recommendation
is report-only, for a human (or, later, the safety kernel of ADR 0002) to
approve. This keeps the project's separation intact: the AI proposes, the
reconcile loop enforces, a human approves. The model is not the control loop.

The output is guarded, not trusted. A recommendation to change to a preset
outside the approved set is downgraded to "investigate"; an unrecognized action
becomes "hold"; a missing confidence becomes "low". A weak or hallucinating model
therefore cannot propose anything unsafe. The whole sensing path is receive-only.

## The loop

1. **Sense** with the SDR (`hackrf_sweep`, receive-only).
2. **Reduce and classify** with `nephmeshctl`: per-band occupancy, peak, noise
   floor, and the classified emissions (packet-shaped LoRa versus continuous or
   wideband interference).
3. **Advise**: hand that situation to a local model and parse a structured,
   validated recommendation.

```sh
ollama pull qwen3.5:2b
nephmeshctl advise -f sweep.csv
```

Any local OpenAI-compatible server (`llama-server`, vLLM, LM Studio, LocalAI)
works with the same report-only guardrail via `-backend openai`:

```sh
nephmeshctl advise -f sweep.csv -backend openai -url http://localhost:8080 -model local-model
```

`-num-gpu 0` forces CPU inference so a capable model runs in system RAM on a
memory-tight edge host (some SBCs share RAM between CPU and GPU, so a model that
will not fit the GPU alongside the SDR still fits on the CPU). `-num-gpu` and
automatic thinking suppression for the default model apply to the Ollama backend
only.

## Captured runs

Both are real, on the bench (2026-08-09), reasoning over a live HackRF Pro sweep
of the 902-928 MHz band (~33% occupancy, a wideband emission detected).

The bench used the larger optional model (`-model qwen2.5:14b`) on a nearby GPU:

```
recommendation: hold (confidence medium)
  rationale: Occupancy is slightly above recommended ceiling but not significantly
  so. The wideband emission could be a false positive or transient.
```

That was a real captured run from an earlier prompt that printed the 25%
single-channel guideline beside whole-band occupancy. The current `advise`
prompt labels band occupancy as the fraction of frequency-time cells across the
whole band and lists the 25% guideline separately as a single-LoRa-channel
`channelUtilization` reference so a quiet band is not compared against a
single-channel ceiling.

Edge-resident model (a tiny local model on the sensor host, the only size that
fits alongside the SDR in shared memory):

```
recommendation: hold (confidence low)
  rationale: model returned an unrecognized action; defaulting to hold. ...
```

The tiny model's structured output was malformed, and the guardrail safely
downgraded it to hold rather than trusting it. That is the safety design working
on real hardware: a bad model cannot cause a bad proposal.

## Honest limits

- Model quality and memory trade off on the edge. A capable model reasons well
  but needs real memory; the model that fits a constrained sensor host is weak
  enough that the guardrails, not the model, carry the safety. That is by design,
  but it means the interesting reasoning currently wants a capable model nearby
  rather than on the smallest node.
- This is advisory research, not autonomy. Wiring a recommendation to actuation
  stays gated behind the safety kernel (ADR 0002). The value here is that the
  proposal is grounded in real sensed spectrum and cannot escape the approved,
  report-only envelope.
