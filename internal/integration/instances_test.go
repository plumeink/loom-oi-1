package integration

import "github.com/wyw-ai/loom-core/storage"

// Preconfigured subscriptions and execution policies name a fixed physical
// instance. User-facing workflows discover refs from the consumer directory.
func instanceRef(channel, host, app, pkg string) string {
	return "inst-" + storage.Digest(channel, host, app, pkg)[:30]
}
func localRef(channel, app string) string { return instanceRef(channel, channel, app, "") }

// Bind to the actual advertised operation, including a revision when the
// instance is pinned. Never guess a revision from the package's version.
func (d deviceTrial) instance(token, channel, app string) map[string]any {
	d.t.Helper()
	var found map[string]any
	for _, row := range d.catalog(token) {
		if metadata, _ := row["metadata"].(map[string]any); row["app"] != app || metadata["workspace_id"] != nil {
			continue
		}
		for _, member := range row["actions"].([]any) {
			src := member.(map[string]any)["source"].(map[string]any)
			if src["channel"] != channel || src["app"] != app {
				continue
			}
			if found != nil {
				d.t.Fatalf("more than one %s/%s instance", channel, app)
			}
			found = row
			break
		}
	}
	if found == nil {
		d.t.Fatalf("missing %s/%s instance", channel, app)
	}
	return found
}
func boundInput(row map[string]any, action string, args map[string]any) map[string]any {
	payload := map[string]any{"instance_ref": row["id"], "action": action, "arguments": args}
	if rev := row["revision"]; rev != nil {
		payload["expected_revision"] = rev
	}
	for _, item := range row["actions"].([]any) {
		member := item.(map[string]any)
		if member["name"] == action {
			payload["expected_source"] = member["source"]
			break
		}
	}
	return payload
}
