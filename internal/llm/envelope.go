package llm

import (
	"encoding/json"
	"errors"
	"strings"
)

// DecodeJSON finds the first JSON object or array in a model reply and
// decodes it into v. Models sometimes wrap JSON in prose or code fences.
func DecodeJSON(reply string, v any) error {
	for i, r := range reply {
		if r != '{' && r != '[' {
			continue
		}
		dec := json.NewDecoder(strings.NewReader(reply[i:]))
		if err := dec.Decode(v); err == nil {
			return nil
		}
	}
	return errors.New("no JSON found in model reply")
}

// Fenced returns the body of the last ``` fenced block in s, or "" if none.
func Fenced(s string) string {
	end := strings.LastIndex(s, "\n```")
	if end < 0 {
		return ""
	}
	start := strings.LastIndex(s[:end], "```")
	if start < 0 {
		return ""
	}
	body := s[start+3 : end]
	if nl := strings.IndexByte(body, '\n'); nl >= 0 {
		body = body[nl+1:] // drop the language tag line
	}
	return body
}
