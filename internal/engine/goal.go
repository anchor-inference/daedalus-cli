package engine

// Goal is what the person set with /goal, as `session.open` and `goal.changed` give it.
type Goal struct {
	Text  string `json:"text"`
	State string `json:"state"`
	// Phase is what a running goal does: "working", "waiting" for the background, or "judging".
	Phase   string `json:"phase"`
	Started int64  `json:"started"`
	Turns   int    `json:"turns"`
	// Ms is the time it ran, counted up to At.
	Ms        int64      `json:"ms"`
	At        int64      `json:"at"`
	CostUSD   float64    `json:"cost_usd"`
	CostKnown bool       `json:"cost_known"`
	Limits    GoalLimits `json:"limits"`
	// Reason says why it does not run: a limit, the judge's summary, its question.
	Reason string `json:"reason"`
}

// GoalLimits pause a goal; 0 is no limit. Quiet turns called no tool, one after another.
type GoalLimits struct {
	Turns      int     `json:"turns"`
	Minutes    float64 `json:"minutes"`
	CostUSD    float64 `json:"cost_usd"`
	QuietTurns int     `json:"quiet_turns"`
}

type GoalChanged struct {
	Goal *Goal `json:"goal"`
}

// GoalNote is a verdict of the judge, or why a goal paused.
type GoalNote struct {
	State     string  `json:"state"`
	Text      string  `json:"text"`
	NextStep  string  `json:"next_step"`
	Turns     int     `json:"turns"`
	Ms        int64   `json:"ms"`
	CostUSD   float64 `json:"cost_usd"`
	CostKnown bool    `json:"cost_known"`
	At        int64   `json:"at"`
}

// SetGoal is a message like any other, with limits. Without a text it changes the limits of the goal
// there is.
type SetGoal struct {
	SendTurn
	Limits *GoalLimits `json:"limits,omitempty"`
}
