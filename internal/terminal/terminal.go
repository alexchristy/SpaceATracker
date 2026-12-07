package terminal

import (
	"github.com/alexchristy/SpaceATracker/internal/store/dbgen"
)

type Terminal struct {
	ID      int32
	Name    string
	PageURL string
}

type ReviewCfg struct {
	TerminalID int32
	Reason     dbgen.TerminalReviewReason
	Payload    ReviewPayload
}
type ReviewPayload struct {
	ProposedName *string `json:"proposed_name,omitempty"`
	CurrentName  *string `json:"current_name,omitempty"`
}
