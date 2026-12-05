Draft a plan for the user's goal, using their answers to your questions, the repo map and DUCK.md. Use exactly this markdown format:

# <short title>
status: active

## Goal
<one or two sentences>

## Decisions
- <decision> — <reason>

## Risks
- <risk> (<accepted, or the mitigation>)

## Steps
- [ ] 1. <step, naming files in backticks> — <owner>

Rules:
- 3 to 7 steps, each small enough to finish and test on its own.
- Name the files each step touches in backticks.
- Owner is one of: you (the user writes it), pair (the user writes the core, the duck scaffolds), duck (the duck proposes all of it). Writing mode {{mode_name}}: in learn mode give the user most core logic; in ship mode give the duck more; boilerplate, wiring and test fixtures lean to duck, business logic and design decisions lean to you.
- Reply with only the plan markdown, no preamble.
