package api

import (
	"fmt"
	"slices"
	"strings"
)

const (
	ReplyDone    = "done"
	ReplyPartial = "partial"
	ReplyNotDone = "not_done"
)

type Reply struct {
	ID     string `json:"id"`
	Status string `json:"status"`
	Text   string `json:"reply"`
}

type SentNotes struct {
	Notes   []Note  `json:"notes"`
	Replies []Reply `json:"replies,omitempty"`
}

func (s *SentNotes) Add(n Note) {
	if strings.TrimSpace(n.Text) == "" || slices.ContainsFunc(s.Notes, func(o Note) bool { return o.Same(n) && o.Text == n.Text }) {
		return
	}
	n.ID, n.Version = fmt.Sprintf("note-%d", len(s.Notes)+1), ""
	s.Notes = append(s.Notes, n)
}

func (s SentNotes) Texts() (out []string) {
	for _, n := range s.Notes {
		if text := NotesText([]Note{n}); text != "" {
			out = append(out, "["+n.ID+"] "+text)
		}
	}
	return out
}

func (s SentNotes) IDs() (out []string) {
	for _, n := range s.Notes {
		out = append(out, n.ID)
	}
	return out
}

func (s SentNotes) Reply(id string) (Reply, bool) {
	i := slices.IndexFunc(s.Replies, func(r Reply) bool { return r.ID == id })
	if i < 0 {
		return Reply{ID: id}, false
	}
	return s.Replies[i], true
}

func (s *SentNotes) Answer(replies []Reply) {
	ids := s.IDs()
	for _, r := range replies {
		if !slices.Contains(ids, r.ID) || r.Status != ReplyDone && r.Status != ReplyPartial && r.Status != ReplyNotDone {
			continue
		}
		s.Replies = append(slices.DeleteFunc(s.Replies, func(o Reply) bool { return o.ID == r.ID }), r)
	}
}
