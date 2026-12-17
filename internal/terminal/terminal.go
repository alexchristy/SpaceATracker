package terminal

import (
	"github.com/alexchristy/SpaceATracker/internal/store/dbgen"
)

// Terminal represents a Space-A passenger terminal.
type Terminal struct {
	ID      int32
	Name    string
	PageURL string
}

// ReviewCfg holds the parameters required to record a terminal review.
type ReviewCfg struct {
	TerminalID int32
	Reason     dbgen.TerminalReviewReason
	Payload    ReviewPayload
}

// ReviewPayload captures name-change metadata stored alongside a terminal review.
type ReviewPayload struct {
	ProposedName *string `json:"proposed_name,omitempty"`
	CurrentName  *string `json:"current_name,omitempty"`
}
