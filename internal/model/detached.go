package model

import "encoding/hex"

// DetachedTurn tracks the supervisor and the latest committed spool position.
// State holds scheduler metadata that must survive a service restart.
type DetachedTurn struct {
	BridgeID, BridgeState                                                  string
	RetryOf                                                                string // Previous attempt to retire in the creation transaction.
	MessageID, ThreadID, Token, SpoolPath, ControlPath, StartedAt, Version string
	PID                                                                    int
	NativeSteer                                                            bool
	Sequence, Offset                                                       int64
	State                                                                  string
}

type DetachedCheckpoint struct {
	SupervisorVersion            string
	SupervisorPID                int
	Message                      MessagePatch
	Plan                         *ThreadPlan
	SessionID, Driver            string
	ContextTokens, ContextWindow int
	DeliveredSteerID             string
	Split                        *SteerSplit // applied with DeliveredSteerID
	// Called inside the transaction once the store has assigned Before.ID
	// and populated RequestIDs. Only an applied split replaces State.
	SplitState func() (string, error)
}

type DetachedFinish struct {
	ThreadID string
	// Status is the outcome before considering an unresolved user handoff.
	Status          string
	Summary         *string
	RuntimeNotice   **RuntimeNotice
	IncrementUnread bool
	Continuation    *DetachedContinuation
}

// DetachedContinuation preserves queue priority between settling one turn and
// atomically claiming its successor.
type DetachedContinuation struct {
	ThreadID, MessageID, Prefix string
	Steers                      []string
}

// DetachedAgentGroup pairs the agent's group number with a private lease
// identity. The lease stays held through the final process-group signal.
type DetachedAgentGroup struct {
	PGID     int    `json:"pgid"`
	Identity string `json:"identity"`
}

func (g DetachedAgentGroup) Valid() bool {
	_, err := hex.DecodeString(g.Identity)
	return g.PGID > 1 && len(g.Identity) == 32 && err == nil
}
