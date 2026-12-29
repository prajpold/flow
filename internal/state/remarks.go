package state

import (
	"encoding/json"

	"github.com/prajpold/flow/internal/api"
)

func (t Task) Remarks() []api.Remark {
	var out []api.Remark
	text, err := t.Read(RemarksFile)
	if err != nil || json.Unmarshal([]byte(text), &out) != nil {
		return nil
	}
	return out
}

func (t Task) SaveRemarks(list []api.Remark) error {
	data, err := json.MarshalIndent(append([]api.Remark{}, list...), "", "  ")
	if err != nil {
		return err
	}
	return t.Write(RemarksFile, append(data, '\n'))
}
