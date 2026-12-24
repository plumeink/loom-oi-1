package ois

import (
	"context"
	"encoding/json"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/wyw-ai/loom-core/storage"
	"github.com/wyw-ai/loom-oi/internal/protocol"
)

// Only an authenticated program parent may nominate local bindings. Never
// forward the binding table or its principal to the device running the code.
type localBinding struct {
	InstanceRef string                  `json:"instance_ref"`
	Action      string                  `json:"action"`
	Source      Source                  `json:"expected_source"`
	Selector    string                  `json:"selector,omitempty"`
	Required    bool                    `json:"required,omitempty"`
	Wrapped     bool                    `json:"wrapped,omitempty"`
	Forward     []string                `json:"forward,omitempty"`
	Choices     map[string]localBinding `json:"choices,omitempty"`
	Revision    string                  `json:"expected_revision,omitempty"`
}

// A caller can pre-bind a finite choice of destinations. Labels are opaque to
// OIS. No instance, source or revision ever comes from the program arguments.
func (b localBinding) valid() bool {
	if b.Selector == "" {
		return len(b.Forward) == 0 && len(b.Choices) == 0 && !b.Required && !b.Wrapped && validID(b.InstanceRef) && validID(b.Action) && b.Source.Channel != "" && b.Source.App != "" && b.Source.Action != ""
	}
	if b.InstanceRef != "" || b.Action != "" || b.Source != (Source{}) || b.Revision != "" || len(b.Choices) == 0 || (len(b.Choices)+len(b.Forward) > 1 && !b.Required) {
		return false
	}
	seen := make(map[string]bool, len(b.Forward))
	for _, label := range b.Forward {
		if _, local := b.Choices[label]; label == "" || local || seen[label] {
			return false
		}
		seen[label] = true
	}
	for label, choice := range b.Choices {
		if label == "" || choice.Selector != "" || !choice.valid() {
			return false
		}
	}
	return true
}

// Unknown or malformed targets must fail locally. Only labels explicitly
// delegated back to the caller may enter the ordinary callback path.
func (b localBinding) forward(input map[string]any) bool {
	label, ok := input[b.Selector].(string)
	return ok && slices.Contains(b.Forward, label)
}

func (b localBinding) selectInput(input map[string]any) (localBinding, map[string]any, bool) {
	if b.Selector == "" {
		return b, input, true
	}
	value, present := input[b.Selector]
	label, _ := value.(string)
	if !present && !b.Required && len(b.Choices) == 1 {
		for k := range b.Choices {
			label = k
		}
	}
	chosen, ok := b.Choices[label]
	if !ok {
		return localBinding{}, nil, false
	}
	args := maps.Clone(input)
	delete(args, b.Selector)
	if b.Wrapped {
		raw, valid := args["arguments"].(map[string]any)
		if !valid || len(args) != 1 {
			return localBinding{}, nil, false
		}
		args = raw
	}
	return chosen, args, true
}

type localReceipt struct {
	Child     string          `json:"child_id"`
	Name      string          `json:"action"`
	Arguments map[string]any  `json:"arguments"`
	Call      string          `json:"call_id"`
	Status    string          `json:"status"`
	Result    json.RawMessage `json:"result,omitempty"`
	Error     *protocol.Error `json:"error,omitempty"`
	Omitted   bool            `json:"result_omitted,omitempty"`
}
type localAttempt struct {
	fingerprint string
	receipt     localReceipt
	done        chan struct{}
}
type localDirectoryKey struct{}
type localMemberKey struct{}
type localDirectory struct {
	tools    map[string]bool
	bindings map[string]localBinding
	mu       sync.Mutex
	closed   bool
	calls    map[string]*localAttempt
	order    []string
	bytes    int
}

// A delegated request cannot invoke another executor, a device manager,
// a workspace alias or a reverse SDK entry. Recheck on the dispatch replica.
func (s *Server) localMemberLocked(id string, src Source) bool {
	ch := s.state.Channels[src.Channel]
	p := s.state.Published[id]
	// A bare files/shell/skills provider can declare its capability before
	// any project exists. Only actual bindings or managers need mediation.
	role := s.sourceAppLocked(src).Workspace
	if src.App == "oic" || s.sdkPeerLocked(src.Channel) != "" || p.Management || p.Aggregate ||
		slices.Contains(ch.ManagedApps, src.App) || slices.Contains(ch.DelegateActions, src.App+"."+src.Action) ||
		s.isManagerLocked(id) || s.state.WorkspaceHosts[id] != "" || s.state.WorkspaceSources[instanceKey(src)] != "" ||
		(role != nil && (role.Role == "manager" || role.Role == "member" || role.WorkspaceID != "")) {
		return false
	}
	for instance, publication := range s.state.Published {
		if !publication.Aggregate {
			continue
		}
		for _, member := range s.state.Bindings[instance].Actions {
			if member.Source == src {
				return false
			}
		}
	}
	return true
}

func (d *localDirectory) invoke(ctx context.Context, s *Server, parent *nativeParent, bearer string, b localBinding, f protocol.Frame) outcome {
	deny := func(msg string) outcome { return outcome{err: protocol.Err("FORBIDDEN", msg)} }
	binding, args, ok := b.selectInput(f.Input)
	if !ok {
		return outcome{err: protocol.Err("INVALID_TARGET", "choose a listed destination and use the advertised parameter shape")}
	}
	// Bind idempotency and the audit to the full selection, not just app input.
	sig, _ := json.Marshal([]any{f.Action, f.Input})
	hash := storage.Digest(string(sig))
	d.mu.Lock()
	if d.closed || parent.ctx.Err() != nil || !time.Now().Before(parent.deadline) {
		d.mu.Unlock()
		return deny("program already settled")
	}
	if prior := d.calls[f.ChildID]; prior != nil {
		d.mu.Unlock()
		if prior.fingerprint != hash {
			return outcome{err: protocol.Err("REQUEST_CONFLICT", "child ID reused with different arguments")}
		}
		select {
		case <-ctx.Done():
			return outcome{err: protocol.Err("CALL_RESULT_UNKNOWN", "duplicate awaiting result")}
		case <-prior.done:
			return outcome{result: prior.receipt.Result}
		}
	}
	if len(d.calls) >= 128 || d.bytes+len(sig) > 512<<10 {
		d.mu.Unlock()
		return outcome{err: protocol.Err("CAPACITY_EXCEEDED", "delegated invocation audit limit")}
	}
	a := &localAttempt{fingerprint: hash, done: make(chan struct{}), receipt: localReceipt{Child: f.ChildID, Name: f.Action, Arguments: f.Input, Status: "unknown"}}
	d.calls[f.ChildID] = a
	d.order = append(d.order, f.ChildID)
	d.bytes += len(sig)
	d.mu.Unlock()

	ctx, stop := context.WithDeadline(ctx, parent.deadline)
	defer stop()
	ctx = context.WithValue(ctx, localMemberKey{}, true)
	stable := storage.Digest(parent.peer, parent.request, f.ChildID)
	id, res := s.invoke(ctx, binding.InstanceRef, binding.Action, args, bearer, true, "", &binding.Source, stable, binding.Revision)
	data, _ := json.Marshal(res.mcpBody(id))
	status := "succeeded"
	if res.err != nil {
		status = "failed"
		if id == "" {
			status = "rejected"
		}
		switch res.err.Code {
		case "CALL_RESULT_UNKNOWN":
			status = "unknown"
		case "CANCELLED":
			status = "cancelled"
		}
	}
	d.mu.Lock()
	a.receipt.Call, a.receipt.Status, a.receipt.Result, a.receipt.Error = id, status, data, res.err
	close(a.done)
	d.mu.Unlock()
	return outcome{result: data}
}

func (d *localDirectory) finish() []localReceipt {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.closed = true
	records := make([]localReceipt, 0, len(d.order))
	for _, id := range d.order {
		r := d.calls[id].receipt
		d.bytes += len(r.Result)
		if d.bytes > 768<<10 {
			r.Result = nil
			r.Omitted = true
		}
		records = append(records, r)
	}
	return records
}
