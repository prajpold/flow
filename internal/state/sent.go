package state

import (
	"encoding/json"

	"github.com/prajpold/flow/internal/api"
)

func (t Task) SentNotes() api.SentNotes {
	var out api.SentNotes
	text, err := t.Read(SentNotesFile)
	if err != nil || json.Unmarshal([]byte(text), &out) != nil {
		return api.SentNotes{}
	}
	return out
}

func (t Task) SaveSentNotes(s api.SentNotes) error {
	data, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	return t.Write(SentNotesFile, append(data, '\n'))
}
