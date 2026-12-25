package protocol

// DeviceRegistry is a fixed read contract on the registered OIS connection.
// No endpoint or credential is supplied by the advertisement.
type DeviceRegistry struct {
	InstanceID  string            `json:"instance_id"`
	InstanceRef string            `json:"instance_ref"`
	SourceHost  string            `json:"source_host"`
	Sources     map[string]Source `json:"sources"`
}

// Valid permits a subset of the read API, always including discovery and
// resolution. Reject aliases and mixed origins, including write aliases.
func (r *DeviceRegistry) Valid() bool {
	if r == nil || r.InstanceID == "" || r.InstanceRef == "" || r.SourceHost == "" {
		return false
	}
	channel := r.Sources["resolve_package"].Channel
	if channel == "" || r.Sources["search_packages"].Channel != channel {
		return false
	}
	for name, src := range r.Sources {
		switch name {
		case "search_packages", "resolve_package", "list_versions", "get_package", "search_bundles", "get_bundle":
		default:
			return false
		}
		if src.Channel != channel || src.App != "registry" || src.Action != name {
			return false
		}
	}
	return true
}
