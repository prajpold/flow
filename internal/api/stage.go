package api

import "time"

const (
	AgentLog = "agent.log"
	TestsLog = "tests.log"
)

type Stage string

const (
	StagePlan   Stage = "plan"
	StageCode   Stage = "code"
	StageTests  Stage = "tests"
	StageReview Stage = "review"
)

var Stages = []Stage{StagePlan, StageCode, StageTests, StageReview}

func (s State) Stage() Stage {
	phase := s.Phase
	if s.Blocked != nil {
		phase = s.Blocked.ResumePhase
	}
	switch phase {
	case Plan, PlanReview:
		return StagePlan
	case Implement:
		return StageCode
	case AutoReview:
		switch s.Step {
		case StepTests:
			return StageTests
		case StepReview, StepArchive:
			return StageReview
		}
		return StageCode
	}
	return ""
}

func (s State) clock() Stage {
	if s.Phase.Working() && s.Run.Active && !s.Run.Queued {
		return s.Stage()
	}
	return ""
}

func (s *State) Clock(before State, now time.Time) {
	from, to := before.clock(), s.clock()
	if from == to {
		return
	}
	times := map[Stage]int{}
	for k, v := range s.StageTimes {
		times[k] = v
	}
	if from != "" {
		times[from] = int(now.Sub(before.StageSince).Seconds())
	}
	s.StageTimes, s.StageSince = times, time.Time{}
	if to != "" {
		s.StageSince = now
	}
}
