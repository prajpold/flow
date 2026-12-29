package plan

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
)

type Comment struct {
	ID       string `json:"id"`
	Place    Place  `json:"place,omitzero"`
	Version  string `json:"version,omitempty"`
	Revision int    `json:"revision"`
	Text     string `json:"text"`
	Quote    string `json:"quote,omitempty"`
}

func (c Comment) Same(o Comment) bool { return c.ID == o.ID && c.Place == o.Place }

func (c Comment) hash() string {
	return Version(strconv.Itoa(c.Revision), c.Text, c.Quote, c.Place.File, strconv.Itoa(c.Place.Line), c.Place.Scenario, c.Place.Field)
}

func Version(parts ...string) string {
	sum := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
	return hex.EncodeToString(sum[:])[:16]
}

type Conflict struct {
	Text    string
	Version string
	Gone    bool
}

func (e *Conflict) Error() string {
	if e.Gone {
		return "this comment was deleted in another window"
	}
	return "this comment was changed in another window"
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
	for i := range c.Drafts {
		c.Drafts[i].Version = c.Drafts[i].hash()
	}
	return c, nil
}

func (c Comments) Marshal() ([]byte, error) {
	c.Drafts = slices.Clone(c.Drafts)
	for i := range c.Drafts {
		c.Drafts[i].Version = ""
	}
	data, err := json.MarshalIndent(c, "", "  ")
	return append(data, '\n'), err
}

func (c *Comments) Draft(p Plan, one Comment) error {
	i := slices.IndexFunc(c.Drafts, one.Same)
	quote, known := p.At(one.ID, one.Place)
	next := Comment{ID: one.ID, Place: one.Place, Revision: p.Revision, Text: strings.TrimSpace(one.Text), Quote: quote}
	next.Version = next.hash()
	switch {
	case i < 0 && next.Text == "" || i >= 0 && c.Drafts[i].Text == next.Text:
	case i < 0 && one.Version != "":
		return &Conflict{Gone: true}
	case i >= 0 && c.Drafts[i].Version != one.Version:
		return &Conflict{Text: c.Drafts[i].Text, Version: c.Drafts[i].Version}
	case next.Text == "":
		c.Drafts = slices.Delete(c.Drafts, i, i+1)
	case !known && one.ID != General:
	case i >= 0:
		c.Drafts[i] = next
	default:
		c.Drafts = append(c.Drafts, next)
	}
	return nil
}

func (c *Comments) Send(p Plan, extra string) {
	if extra = strings.TrimSpace(extra); extra != "" {
		c.Drafts = append(c.Drafts, Comment{ID: General, Revision: p.Revision, Text: extra})
	}
	if len(c.Drafts) == 0 {
		return
	}
	drafts := slices.Clone(c.Drafts)
	for i := range drafts {
		drafts[i].Version = ""
	}
	round := c.SentFor(p.Revision)
	c.Sent = slices.DeleteFunc(c.Sent, func(r Round) bool { return r.Revision == p.Revision })
	c.Sent = append(c.Sent, Round{Revision: p.Revision, Comments: append(round, drafts...)})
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

func TextOf(list []Comment) string {
	var parts []string
	for _, c := range list {
		where := c.ID
		if c.Place != (Place{}) {
			where += ", " + c.Place.String()
		}
		if c.Quote != "" {
			where += ":\n> " + c.Quote
		}
		parts = append(parts, where+"\n\n"+c.Text)
	}
	return strings.Join(parts, "\n\n")
}
