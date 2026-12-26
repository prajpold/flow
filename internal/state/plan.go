package state

import (
	"fmt"

	"github.com/prajpold/flow/internal/plan"
)

func (t Task) Plan() (p plan.Plan, sum string, found bool, err error) {
	text, err := t.Read(PlanFile)
	if err != nil || text == "" {
		return p, "", false, err
	}
	if p, err = plan.Parse([]byte(text)); err != nil {
		return p, "", false, fmt.Errorf("%s: %w", t.Path(PlanFile), err)
	}
	return p, plan.Sum([]byte(text)), true, nil
}

func (t Task) SavePlan(p plan.Plan) error {
	data, err := p.Marshal()
	if err != nil {
		return err
	}
	return t.Write(PlanFile, data)
}

func (t Task) Comments() (plan.Comments, error) {
	text, err := t.Read(CommentsFile)
	if err != nil {
		return plan.Comments{}, err
	}
	c, err := plan.ParseComments(text)
	if err != nil {
		err = fmt.Errorf("%s: %w", t.Path(CommentsFile), err)
	}
	return c, err
}

func (t Task) SaveComments(c plan.Comments) error {
	data, err := c.Marshal()
	if err != nil {
		return err
	}
	return t.Write(CommentsFile, data)
}

func (t Task) Progress() (done, all int, err error) {
	text, err := t.Read(ProgressFile)
	if err != nil || text == "" {
		return 0, 0, err
	}
	if n, _ := fmt.Sscanf(text, "%d/%d", &done, &all); n != 2 {
		return 0, 0, nil
	}
	return done, all, nil
}
