package protocol

// ExecutionGrant is a non-transferable view of the authorization held by the
// two authenticated Hosts. Only this view is passed to program/device workers.
type ExecutionGrant struct {
	OperationID          string   `json:"operation_id"`
	ControllerGeneration int64    `json:"controller_generation"`
	IntentRevision       int64    `json:"intent_revision"`
	ExpiresAtMS          int64    `json:"expires_at_ms"`
	ProgramID            string   `json:"program_id"`
	Revision             string   `json:"revision"`
	InstanceRef          string   `json:"instance_ref"`
	SurfaceID            string   `json:"surface_id"`
	Actions              []string `json:"actions"`
	Keys                 []string `json:"keys"`
	Buttons              []string `json:"buttons,omitempty"`
	MaxMove              int64    `json:"max_move,omitempty"`
	ReadOnly             bool     `json:"read_only"`
	MaxObservations      int64    `json:"max_observations"`
	ObservationActions   []string `json:"observation_actions"`
	MaxDurationMS        int64    `json:"max_duration_ms"`
	MaxSteps             int64    `json:"max_steps"`
}

// ExecutionRoute travels only on the authenticated OIS -> OIC connection.
// Command names map to fixed sources, independent of any names in App input.
type ExecutionRoute struct {
	Mode              string            `json:"mode"`
	Controller        Source            `json:"controller"`
	ControllerWorkers []string          `json:"controller_workers,omitempty"`
	DeviceWorkers     []string          `json:"device_workers"`
	Targets           map[string]Source `json:"targets"`
	Identity          string            `json:"identity"`
	InstanceRef       string            `json:"instance_ref"`
	ExpiresAtMS       int64             `json:"expires_at_ms"`
	Local             bool              `json:"local"`
	ReleaseActions    []string          `json:"release_actions,omitempty"`
	LeaseID           string            `json:"lease_id,omitempty"`
}
