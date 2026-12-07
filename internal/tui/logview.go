package tui

import "charm.land/bubbles/v2/viewport"

// logView is a scrollable, wrapping text area that follows its end until the
// user scrolls up. Streamed model output and logs use it.
type logView struct {
	vp      viewport.Model
	content string
	follow  bool
}

func newLogView() logView {
	vp := viewport.New()
	vp.SoftWrap = true
	return logView{vp: vp, follow: true}
}

func (l *logView) set(s string) {
	l.content = s
	l.vp.SetContent(s)
	if l.follow {
		l.vp.GotoBottom()
	}
}

func (l *logView) append(s string) { l.set(l.content + s) }

// scroll handles a scrolling key and reports whether it was one.
func (l *logView) scroll(key string) bool {
	switch key {
	case "up", "k":
		l.vp.ScrollUp(1)
	case "down", "j":
		l.vp.ScrollDown(1)
	case "pgup", "ctrl+u":
		l.vp.HalfPageUp()
	case "pgdown", "ctrl+d":
		l.vp.HalfPageDown()
	case "home", "g":
		l.vp.GotoTop()
	case "end", "G":
		l.vp.GotoBottom()
	default:
		return false
	}
	l.follow = l.vp.AtBottom()
	return true
}

func (l *logView) view(w, h int) string {
	l.vp.SetWidth(w)
	l.vp.SetHeight(h)
	if l.follow {
		l.vp.GotoBottom()
	}
	return l.vp.View()
}
