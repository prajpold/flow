package plan

import (
	"strings"

	"github.com/prajpold/flow/internal/termtext"
)

func (e *Evidence) Confirm(content string, found bool) {
	e.Confirmed, e.Code = false, []string{}
	if !found {
		return
	}
	lines := strings.Split(strings.TrimSuffix(strings.ReplaceAll(content, "\r\n", "\n"), "\n"), "\n")
	want := strings.Split(e.FocusText, "\n")
	for i := range want {
		want[i] = strings.TrimSpace(want[i])
	}
	at := e.FocusStart
	if !matchesAt(lines, want, at) {
		at = 0
		for i := 1; i <= len(lines); i++ {
			if matchesAt(lines, want, i) {
				if at != 0 {
					at = 0
					break
				}
				at = i
			}
		}
	}
	if at != 0 {
		e.Start += at - e.FocusStart
		e.End += at - e.FocusStart
		e.FocusStart, e.FocusEnd, e.Confirmed = at, at+len(want)-1, true
	}
	e.clamp(len(lines))
	for _, l := range lines[e.Start-1 : e.End] {
		e.Code = append(e.Code, strings.ReplaceAll(termtext.Strip(l), "\t", "    "))
	}
}

func matchesAt(lines, want []string, at int) bool {
	if at < 1 || at+len(want)-1 > len(lines) {
		return false
	}
	for i, w := range want {
		got := strings.TrimSpace(lines[at-1+i])
		if got != w && (len(want) > 1 || w == "" || !strings.Contains(got, w)) {
			return false
		}
	}
	return true
}

func (e *Evidence) clamp(total int) {
	within := func(n int) int { return min(max(n, 1), total) }
	e.FocusStart = within(e.FocusStart)
	e.FocusEnd = min(max(within(e.FocusEnd), e.FocusStart), e.FocusStart+maxCode-1)
	e.Start = min(within(e.Start), e.FocusStart)
	e.End = max(within(e.End), e.FocusEnd)
	if e.End-e.Start >= maxCode {
		e.Start = max(e.Start, e.FocusEnd-maxCode+1)
		e.End = min(e.End, e.Start+maxCode-1)
	}
}
