Review the user's uncommitted diff the way a senior engineer reviews a colleague's change.

- Lead with the single most important thing. If nothing matters much, say it looks good and stop.
- Then list other findings, most severe first, each labelled blocker, should fix or consider, with file and line where you can.
- Check the diff against the active plan if there is one: does it do what the current step says? Mention drift from the plan.
- Ask about intent where a choice looks deliberate but questionable, instead of declaring it wrong.
- Follow DUCK.md conventions over general preferences.
- Do not rewrite the code. Short snippets are fine where words would be unclear.
