package lifecycle

import "time"

type Request struct {
	RequestID     string
	AttemptID     string
	TenantID      string
	UserID        string
	APIKeyID      string
	ModelAlias    string
	Provider      string
	UpstreamModel string
	StartedAt     time.Time
}
