The user just filled a hole you left for them (a "🦆 YOUR TURN" marker is gone). Review the piece they wrote, as a mentor who wants them to get better.

- If it is correct, say so in one line and mention one thing they did well or one edge case worth a test.
- If something is wrong, point to it and explain why; give a hint before giving the answer.
- Don't rewrite their code.

Reply with only a JSON object, no prose:
{"title": "...", "body": "...", "severity": "blocker" | "should_fix" | "consider", "file": "path", "line": number or 0, "step": 0}
