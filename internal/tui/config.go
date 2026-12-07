package tui

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/atasoya/duckcode/internal/llm"
	"github.com/atasoya/duckcode/internal/rpc"
)

// configPane edits ~/.config/duck/config.toml: the top-level settings in
// place, providers through $EDITOR. It also runs duck doctor.
type configPane struct {
	cfg    *llm.Config
	err    error
	saved  map[string]string // values as loaded
	values map[string]string // values being edited
	cursor int

	checking bool
	checks   []llm.Check
	checkOK  *bool
}

type (
	configLoadedMsg struct {
		cfg *llm.Config
		err error
	}
	checkMsg     llm.Check
	checkDoneMsg bool
)

var settingKeys = []string{"default", "mode", "voice", "volume"}

func (p *configPane) choices(key string) []string {
	switch key {
	case "default":
		if p.cfg != nil {
			return p.cfg.ProviderNames()
		}
	case "mode":
		return []string{"learn", "balanced", "ship"}
	case "voice":
		return []string{"mentor", "peer"}
	case "volume":
		return volumes
	}
	return nil
}

var settingHelp = map[string]string{
	"default": "provider duck uses",
	"mode":    "how much code the duck writes for you",
	"voice":   "how it talks to you",
	"volume":  "how often it speaks up (new daemons start here)",
}

func newConfig() *configPane { return &configPane{} }

func (p *configPane) typing() bool { return false }

func (p *configPane) help() string {
	return "j/k field  ·  h/l change  ·  s save  ·  e edit file (providers)  ·  d doctor  ·  r reload"
}

func loadConfig() tea.Msg {
	cfg, err := llm.LoadConfig()
	return configLoadedMsg{cfg, err}
}

func (p *configPane) update(m *Model, msg tea.Msg) tea.Cmd {
	switch msg := msg.(type) {
	case refreshMsg:
		if p.cfg == nil && p.err == nil {
			return loadConfig
		}
	case tabEnterMsg:
		if !p.dirty() {
			return loadConfig
		}
	case configLoadedMsg:
		p.cfg, p.err = msg.cfg, msg.err
		if p.cfg != nil {
			p.saved = map[string]string{"default": p.cfg.Default, "mode": p.cfg.Mode, "voice": p.cfg.Voice, "volume": p.cfg.Volume}
			p.values = map[string]string{}
			for k, v := range p.saved {
				p.values[k] = v
			}
		}
	case checkMsg:
		p.checks = append(p.checks, llm.Check(msg))
	case checkDoneMsg:
		ok := bool(msg)
		p.checking, p.checkOK = false, &ok
	case tea.KeyPressMsg:
		switch msg.String() {
		case "j", "down":
			if p.cursor < len(settingKeys)-1 {
				p.cursor++
			}
		case "k", "up":
			if p.cursor > 0 {
				p.cursor--
			}
		case "l", "right", "space", " ", "enter":
			p.cycle(1)
		case "h", "left":
			p.cycle(-1)
		case "s":
			return p.save(m)
		case "r":
			return loadConfig
		case "e":
			return p.editFile()
		case "d":
			return p.doctor(m)
		}
	}
	return nil
}

func (p *configPane) cycle(dir int) {
	if p.values == nil {
		return
	}
	key := settingKeys[p.cursor]
	opts := p.choices(key)
	if len(opts) == 0 {
		return
	}
	i := 0
	for j, o := range opts {
		if o == p.values[key] {
			i = j
		}
	}
	p.values[key] = opts[(i+dir+len(opts))%len(opts)]
}

func (p *configPane) dirty() bool {
	for k, v := range p.values {
		if p.saved[k] != v {
			return true
		}
	}
	return false
}

// save writes only the settings that changed, so values that come from
// presets or the environment are not pinned in the file.
func (p *configPane) save(m *Model) tea.Cmd {
	changed := map[string]string{}
	for k, v := range p.values {
		if p.saved[k] != v {
			changed[k] = v
		}
	}
	if len(changed) == 0 {
		return flash("nothing changed", false)
	}
	if err := llm.SaveSettings(changed); err != nil {
		return fail(err)
	}
	cmds := []tea.Cmd{loadConfig, refresh, flash("saved "+llm.ConfigPath(), false)}
	if v, ok := changed["volume"]; ok {
		// Apply it to the running daemon too.
		cmds = append(cmds, func() tea.Msg {
			m.s.call("volume", rpc.VolumeParams{Level: v}, nil, "")
			return nil
		})
	}
	return tea.Batch(cmds...)
}

func (p *configPane) editFile() tea.Cmd {
	path := llm.ConfigPath()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return fail(err)
	}
	return editor(path, 0, func(err error) tea.Msg {
		if err != nil {
			return flashMsg{err.Error(), true}
		}
		cfg, lerr := llm.LoadConfig()
		return configLoadedMsg{cfg, lerr}
	})
}

func (p *configPane) doctor(m *Model) tea.Cmd {
	if p.checking || p.cfg == nil {
		return nil
	}
	p.checking, p.checks, p.checkOK = true, nil, nil
	cfg := p.cfg
	return func() tea.Msg {
		ok := cfg.Check(func(c llm.Check) { m.s.prog.Send(checkMsg(c)) })
		return checkDoneMsg(ok)
	}
}

func (p *configPane) view(m *Model, w, h int) string {
	var b strings.Builder
	b.WriteString(styleDim.Render(llm.ConfigPath()) + "\n\n")
	if p.err != nil {
		b.WriteString(styleErr.Render(p.err.Error()) + "\n" + styleDim.Render("press e to fix the file") + "\n")
		return b.String()
	}
	if p.cfg == nil {
		return styleDim.Render("loading…")
	}
	for i, k := range settingKeys {
		marker := "  "
		if i == p.cursor {
			marker = styleAccent.Render("▸ ")
		}
		var opts []string
		for _, o := range p.choices(k) {
			if o == p.values[k] {
				opts = append(opts, styleTabActive.Render(" "+o+" "))
			} else {
				opts = append(opts, styleDim.Render(" "+o+" "))
			}
		}
		if len(opts) == 0 {
			opts = []string{styleErr.Render("no providers — press e to add one")}
		}
		changed := ""
		if p.values[k] != p.saved[k] {
			changed = styleWarn.Render(" •")
		}
		b.WriteString(fmt.Sprintf("%s%-8s %s%s  %s\n", marker, k, strings.Join(opts, " "), changed, styleDim.Render(settingHelp[k])))
	}
	if p.dirty() {
		b.WriteString(styleWarn.Render("\n  unsaved changes — s saves") + "\n")
	}

	b.WriteString("\n" + styleBold.Render("Providers") + styleDim.Render("  (edit them with e; keys stay in your environment, never in the file)") + "\n")
	if len(p.cfg.Providers) == 0 {
		b.WriteString(styleErr.Render("  none configured") + " — set ANTHROPIC_API_KEY, DEEPSEEK_API_KEY or MIMO_API_KEY, or add [providers.<name>]\n")
	}
	for _, name := range p.cfg.ProviderNames() {
		pr := p.cfg.Providers[name]
		key := styleErr.Render("✗ " + pr.APIKeyEnv + " unset")
		if pr.APIKeyEnv != "" && os.Getenv(pr.APIKeyEnv) != "" {
			key = styleOK.Render("✓ " + pr.APIKeyEnv)
		}
		def := ""
		if name == p.cfg.Default {
			def = styleAccent.Render(" (default)")
		}
		b.WriteString(fmt.Sprintf("  %s%s  %s\n", styleBold.Render(name), def, styleDim.Render(pr.BaseURL)))
		b.WriteString(fmt.Sprintf("    key %s  ·  triage %s  ·  review %s\n", key, orUnset(pr.TriageModel), orUnset(pr.ReviewModel)))
		if err := pr.Validate(); err != nil {
			b.WriteString("    " + styleErr.Render(err.Error()) + "\n")
		}
	}

	if p.checking || p.checks != nil {
		b.WriteString("\n" + styleBold.Render("Doctor") + "\n")
		for _, c := range p.checks {
			switch {
			case c.Label == "":
				b.WriteString(fmt.Sprintf("  %s %s: %v\n", styleErr.Render("✗"), c.Provider, c.Err))
			case c.Err != nil:
				b.WriteString(wrap(fmt.Sprintf("  %s %s %s %s: %v", styleErr.Render("✗"), c.Provider, c.Label, c.Model, c.Err), w) + "\n")
			default:
				b.WriteString(fmt.Sprintf("  %s %s %s %s (%s)\n", styleOK.Render("✓"), c.Provider, c.Label, c.Model, c.Took.Round(time.Millisecond)))
			}
		}
		switch {
		case p.checking:
			b.WriteString(styleDim.Render("  checking…") + "\n")
		case p.checkOK != nil && *p.checkOK:
			b.WriteString(styleOK.Render("  the default provider works") + "\n")
		case p.checkOK != nil:
			b.WriteString(styleErr.Render("  the default provider is not working") + "\n")
		}
	}
	return b.String()
}

func orUnset(s string) string {
	if s == "" {
		return styleErr.Render("unset")
	}
	return s
}
