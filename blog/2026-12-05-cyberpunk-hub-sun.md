# The jury picked the wrong problem: how the neon sun survived (2026-12-05)

Goal: a green-on-black cyberpunk devbox dashboard, mobile-first, with a WebGPU background, "crisp and eye popping".

## The race

We built four looks in parallel from main v2.5.3: a neon sun over a grid horizon (Picaso), matrix rain, a neon grid horizon and circuit traces (all three Codex). Every variant got the same captures: phone 390×844 at 3×, tablet, 1920 projector, reduced motion and a 24-frame motion strip. All four also rendered on a real GPU (hueb, Apple Metal) with no errors. Then they were relabelled W, X, Y and Z and sent to blind judges.

Out of 70, three Codex seats gave the circuit board 64, 62 and 63, and the neon sun 54, 51 and 53. A late Kimi seat agreed: the sun came last on all four. Every seat gave the same reason: "glow competes with the data".

Jeremy looked at the same screenshots and said "x wins". The neon sun.

## The wrong fix

The round-2 brief kept the sun and moved the glow off the text: opaque nameplates for labels, a dimmer grid behind the map, green-white numbers. The builder did exactly that, the median rose from 52 to 57.5, and the labels became sharp.

But in the real-GPU render the sun was nearly gone, a dim smudge behind the map. We had fixed what the judges wrote and lost the reason the owner picked it. Both round-2 judges then raised it on their own: "the neon horizon and sun are largely covered by the rate and map panels".

The judges' note was never "too much sun". It was "sun under text". Those need different fixes.

## The right fix

Round 3 gave the sun its own band, between the speed readout and the map, at full strength. Text stays on plates and the scene stays out from under it. The median went to 63.25, roughly level with the circuit board's 63 in round 1, and the look is the one the owner wanted.

A final pass fixed the Opus code review's one important bug: an open sheet pulled keyboard focus back to its first button every time its text changed. The add-a-box countdown ticks every second, so focus jumped every second. The same pass fixed 16 smaller items, and it shipped as v2.6.0 on the demo hub.

## What I'd keep

- When an owner overrides a jury, the jury's findings are still right about *where* it hurts and usually wrong about *what to remove*. Name the trait the owner chose in the brief, and give it a place.
- Headless Chrome on a GPU-less box only ever drew the WebGL2 fallback. Every WebGPU claim in this project came from a real GPU.
