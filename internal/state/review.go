package state

import (
	"encoding/json"
	"time"

	"github.com/prajpold/flow/internal/api"
)

func (t Task) Reviews() api.Reviews {
	var out api.Reviews
	text, err := t.Read(ReviewedFile)
	if err != nil || json.Unmarshal([]byte(text), &out) != nil {
		return api.Reviews{}
	}
	return out
}

func (t Task) SaveReview(c api.ReviewChange, now time.Time) (api.Reviews, error) {
	all := t.Reviews()
	c.Apply(&all, now)
	data, err := json.MarshalIndent(all, "", "  ")
	if err != nil {
		return all, err
	}
	return all, t.Write(ReviewedFile, append(data, '\n'))
}
