// Package prompts embeds the provider-neutral prompt files.
package prompts

import (
	"embed"
	"strings"
)

//go:embed *.md
var files embed.FS

// Get returns a prompt with {{name}} placeholders filled from vars.
func Get(name string, vars map[string]string) string {
	data, err := files.ReadFile(name + ".md")
	if err != nil {
		panic("missing prompt " + name)
	}
	s := string(data)
	for k, v := range vars {
		s = strings.ReplaceAll(s, "{{"+k+"}}", v)
	}
	return s
}
