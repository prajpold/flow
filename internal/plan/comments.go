package plan

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
)

type Comment struct {
	ID       string `json:"id"`
	Revision int    `json:"revision"`
	Text     string `json:"text"`
	Quote    string `json:"quote,omitempty"`
}

type Round struct {
	Revision int       `json:"revision"`
	Comments []Comment `json:"comments"`
}

type Comments struct {
	Drafts []Comment `json:"drafts"`
	Sent   []Round   `json:"sent"`
}

func ParseComments(text string) (Comments, error) {
	var c Comments
	if text == "" {
		return c, nil
	}
	if err := strict([]byte(text), &c); err != nil {
		return c, fmt.Errorf("the saved comments are not readable: %w", err)
	}
	return c, nil
}

func (c Comments) Marshal() ([]byte, error) {
	data, err := json.MarshalIndent(c, "", "  ")
	return append(data, '\n'), err
}

func (c *Comments) Draft(p Plan, id, text string) {
	text = strings.TrimSpace(text)
	i := slices.IndexFunc(c.Drafts, func(d Comment) bool { return d.ID == id })
	quote, known := p.Quote(id)
	switch {
	case text == "" && i >= 0:
		c.Drafts = slices.Delete(c.Drafts, i, i+1)
	case text == "" || !known && id != General:
	case i >= 0:
		c.Drafts[i] = Comment{ID: id, Revision: p.Revision, Text: text, Quote: quote}
	default:
		c.Drafts = append(c.Drafts, Comment{ID: id, Revision: p.Revision, Text: text, Quote: quote})
	}
}

func (c *Comments) Send(p Plan, extra string) {
	if extra = strings.TrimSpace(extra); extra != "" {
		c.Drafts = append(c.Drafts, Comment{ID: General, Revision: p.Revision, Text: extra})
	}
	if len(c.Drafts) == 0 {
		return
	}
	round := c.SentFor(p.Revision)
	c.Sent = slices.DeleteFunc(c.Sent, func(r Round) bool { return r.Revision == p.Revision })
	c.Sent = append(c.Sent, Round{Revision: p.Revision, Comments: append(round, c.Drafts...)})
	c.Drafts = nil
}

func (c Comments) SentFor(revision int) []Comment {
	for _, r := range c.Sent {
		if r.Revision == revision {
			return slices.Clone(r.Comments)
		}
	}
	return nil
}

func Text(list []Comment) string {
	var parts []string
	for _, c := range list {
		where := c.ID
		if c.Quote != "" {
			where += ":\n> " + c.Quote
		}
		parts = append(parts, where+"\n\n"+c.Text)
	}
	return strings.Join(parts, "\n\n")
}
