package llm

import "testing"

func TestDecodeJSON(t *testing.T) {
	var v struct{ Speak bool }
	if err := DecodeJSON("Sure. ```json\n{\"speak\": true}\n```", &v); err != nil || !v.Speak {
		t.Fatal(err)
	}
	var qs []string
	if err := DecodeJSON(`Questions: ["a?", "b?"]`, &qs); err != nil || len(qs) != 2 {
		t.Fatal(err)
	}
	if Fenced("I agree.\n\n```markdown\n# P\n```\n") != "# P" {
		t.Fatalf("%q", Fenced("I agree.\n\n```markdown\n# P\n```\n"))
	}
}
