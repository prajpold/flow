package tui

import (
	"fmt"
	"image/color"
	"path"
	"strconv"
	"strings"

	"github.com/prajpold/flow/internal/api"
)

type shownSent struct {
	api.Note
	reply    api.Reply
	answered bool
	at       spot
	placed   bool
	exact    bool
}

func (c *codeView) sent(s api.SentNotes) (out []shownSent) {
	for _, n := range s.Notes {
		one := shownSent{Note: n}
		one.reply, one.answered = s.Reply(n.ID)
		one.at, one.exact = c.anchor(n)
		one.placed = one.at.file != ""
		out = append(out, one)
	}
	return out
}

func (x *codePages) answer(s shownSent) (string, color.Color) {
	p := x.p
	text := strings.TrimSpace(s.reply.Text)
	label, c := "no reply", p.grey
	switch {
	case s.answered && s.reply.Status == api.ReplyDone:
		label, c = "done", p.green
	case s.answered && s.reply.Status == api.ReplyPartial:
		label, c = "partly done", p.yellow
	case s.answered:
		label, c = "not done", p.red
	}
	if text != "" {
		label += ": " + text
	}
	return label, c
}

func (x *codePages) sentStrip(s shownSent, text string, from, width int) []strip {
	out := noteStrips(text, "sent", x.p.grey, x.p.grey, from, width)
	if x.waiting && !s.answered {
		return out
	}
	reply, c := x.answer(s)
	return append(out, noteStrips(reply, "", c, x.p.grey, from, width)...)
}

func (x *codePages) sentStrips(at spot, from, width int) (out []strip) {
	for _, s := range x.sent {
		if !s.placed || s.at != at {
			continue
		}
		text := s.Text
		if !s.exact {
			text = fmt.Sprintf("about line %d: %s\n%s", s.Line, strings.TrimSpace(s.Quote), text)
		}
		out = append(out, x.sentStrip(s, text, from, width)...)
	}
	return out
}

func (x *codePages) answers() (out line) {
	count := map[string]int{}
	for _, s := range x.sent {
		if s.answered {
			count[s.reply.Status]++
		} else {
			count[""]++
		}
	}
	add := func(status, text string, c color.Color) {
		if n := count[status]; n > 0 {
			if len(out) > 0 {
				out = append(out, span{text: ", ", fg: x.p.grey})
			}
			out = append(out, span{text: strconv.Itoa(n) + " " + text, fg: c})
		}
	}
	add(api.ReplyDone, "done", x.p.green)
	add(api.ReplyPartial, "partly", x.p.yellow)
	add(api.ReplyNotDone, "not done", x.p.red)
	add("", "no reply", x.p.peach)
	return append(line{{text: "replies: ", fg: x.p.grey}}, out...)
}

func (x *codePages) openSent(width int) (out []part) {
	for i, s := range x.sent {
		if s.placed && (x.waiting || s.answered && s.reply.Status == api.ReplyDone) {
			continue
		}
		gap := 1
		if len(out) == 0 {
			out, gap = append(out, part{gap: 2, rows: strips([]line{{{text: "Sent comments", fg: x.p.purple}}})}), 0
		}
		label := line{{text: "General comment", fg: x.p.turquoise}}
		if s.File != "" {
			name := path.Base(s.File)
			if s.Line > 0 {
				name += ":" + strconv.Itoa(s.Line)
			}
			label = line{{text: clean(name), fg: x.p.turquoise}}
			if quote := strings.TrimSpace(clean(s.Quote)); quote != "" {
				label = append(label, span{text: "  " + quote, fg: x.p.text})
			}
			if !s.placed {
				label = append(label, span{text: "  no longer in the changes", fg: x.p.peach})
			}
		}
		one := part{id: "sent\x00" + strconv.Itoa(i), gap: gap, rows: strips(wrap(label, width, 0)), notes: x.sentStrip(s, s.Text, 0, width)}
		if s.placed {
			one.ref, one.pick = placeRef(s.at), true
		}
		out = append(out, one)
	}
	return out
}
