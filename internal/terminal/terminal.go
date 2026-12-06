package terminal

import (
	"github.com/alexchristy/SpaceATracker/internal/store/dbgen"
)

type Terminal struct {
	Id      int
	Name    string
	PageURL string
}

type ReviewCfg struct {
	TerminalId int
	Reason     dbgen.TerminalReviewReason
	Payload    ReviewPayload
}
type ReviewPayload struct {
	ProposedName *string `json:"proposed_name,omitempty"`
	CurrentName  *string `json:"current_name,omitempty"`
}
